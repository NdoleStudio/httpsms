package oauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Set CHROME_BIN to a Chromium executable to check the browser's CSP enforcement.
func TestBrowserFollowsCrossOriginConsentCallback(t *testing.T) {
	browser := os.Getenv("CHROME_BIN")
	if browser == "" {
		t.Skip("set CHROME_BIN to run the browser consent test")
	}
	callback := make(chan url.Values, 1)
	client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/callback" && r.Method == http.MethodGet {
			callback <- r.URL.Query()
		}
		fmt.Fprint(w, "Callback received")
	}))
	defer client.Close()

	store := newClientsTestStore(t)
	redirect := client.URL + "/callback"
	registerTestClient(t, store, testClientID, []string{redirect})
	s := newTestOAuthServer(t, store, approvingVerifier())
	page := httptest.NewRecorder()
	s.HandleAuthorize(page, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+validAuthorizeQuery(url.Values{"redirect_uri": {redirect}}), nil))
	require.Equal(t, http.StatusOK, page.Code)
	tx := extractTransactionID(t, page.Body.String())
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/firebase/complete", s.HandleFirebaseComplete)
	mux.HandleFunc("GET /consent", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", s.consentPageCSP("browser-test"))
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<form method="post" action="/oauth/firebase/complete"><input name="transaction_id" value="%s"><input name="browser_completion" value="1"><input name="denied" value="1"></form><script nonce="browser-test">document.forms[0].submit()</script>`, tx)
	})
	issuer := httptest.NewServer(mux)
	defer issuer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// Opt-in local test: the developer selects the browser binary, no shell
	// is involved, and all arguments originate from this test (not HTTP input).
	cmd := exec.CommandContext(ctx, browser, "--headless", "--no-first-run", "--disable-background-networking", "--disable-extensions", "--user-data-dir="+t.TempDir(), "--dump-dom", issuer.URL+"/consent") // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command, go_subproc_rule-subproc
	require.NoError(t, cmd.Run())
	select {
	case query := <-callback:
		require.Equal(t, "access_denied", query.Get("error"))
		require.Empty(t, query.Get("id_token"))
	case <-ctx.Done():
		t.Fatal("browser did not reach the cross-origin callback")
	}
}
