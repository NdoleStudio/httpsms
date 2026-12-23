package oauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"syscall"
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
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/authorize", s.HandleAuthorize)
	mux.HandleFunc("POST /oauth/consent", s.HandleConsent)
	mux.HandleFunc("POST /oauth/firebase/complete", s.HandleFirebaseComplete)
	issuer := httptest.NewUnstartedServer(mux)
	issuerURL := "http://" + issuer.Listener.Addr().String()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/consent" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-browser-test'; connect-src "+issuerURL+"; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<script type="module" nonce="browser-test">
			const body = new URLSearchParams({transaction_id: location.hash.slice(1)})
			const post = async path => (await fetch("%s/oauth/" + path, {method:"POST", body, credentials:"omit", redirect:"error"})).json()
			const details = await post("consent")
			if (details.client_name === "Test Client") {
				body.set("denied","1")
				body.set("browser_completion","1")
				location.replace((await post("firebase/complete")).redirect_uri)
			}
		</script>`, issuerURL)
	}))
	defer web.Close()
	s.config.WebOrigin = web.URL
	issuer.Start()
	defer issuer.Close()
	start := issuer.URL + "/oauth/authorize?" + validAuthorizeQuery(url.Values{"redirect_uri": {redirect}})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	profile := t.TempDir()
	// Chrome helpers can briefly retain profile files after the parent exits.
	t.Cleanup(func() {
		require.Eventually(t, func() bool {
			return os.RemoveAll(profile) == nil
		}, 10*time.Second, 100*time.Millisecond)
	})
	// Opt-in local test: the developer selects the browser binary, no shell
	// is involved, and all arguments originate from this test (not HTTP input).
	cmd := exec.CommandContext(ctx, browser, "--headless", "--no-first-run", "--disable-background-networking", "--disable-extensions", "--user-data-dir="+profile, start) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command, go_subproc_rule-subproc
	// Let Chrome drain its child processes before TempDir removes the profile.
	if runtime.GOOS != "windows" {
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 5 * time.Second
	}
	require.NoError(t, cmd.Start())
	defer func() { cancel(); _ = cmd.Wait() }()
	select {
	case query := <-callback:
		require.Equal(t, "access_denied", query.Get("error"))
		require.Empty(t, query.Get("id_token"))
	case <-ctx.Done():
		t.Fatal("browser did not reach the cross-origin callback")
	}
}
