package oauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newClientsTestStore starts an in-memory miniredis-backed Store for this
// file's Dynamic Client Registration tests.
func newClientsTestStore(t *testing.T) Store {
	t.Helper()

	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	return NewRedisStore(client)
}

// newClientsTestLimiter returns a Redis-backed RegistrationLimiter with
// the production budget, backed by its own miniredis instance so a
// registration test that inspects the store's keys never sees the
// limiter's counter.
func newClientsTestLimiter(t *testing.T) RegistrationLimiter {
	t.Helper()

	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	return NewRedisRegistrationLimiter(client, DefaultRegistrationsPerMinute)
}

// httptest's TLS certificate covers *.example.com. Keep the requested
// hostname for verification; only the TCP connection goes to loopback.
const testMetadataClientID = "https://client.example.com/client.json"

var testMetadataSource = netip.MustParseAddr("192.0.2.10")

func newLocalizedHTTPClient(t *testing.T, server *httptest.Server) *http.Client {
	t.Helper()

	addr := server.Listener.Addr().String()
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, addr)
	}
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{Transport: transport}
}

// publicLookupIP is a stub lookupIP reporting that any host resolves to a
// single public IP address, for tests whose client_id host is a fake
// domain served locally through newLocalizedHTTPClient.
func publicLookupIP(context.Context, string) ([]net.IP, error) {
	return []net.IP{net.ParseIP("93.184.216.34")}, nil
}

func validTestClient(clientID string, redirectURIs []string) Client {
	return Client{
		ID:                      clientID,
		Name:                    "Test Client",
		RedirectURIs:            redirectURIs,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	}
}

func TestClientResolverRejectsPrivateMetadataTarget(t *testing.T) {
	resolver := NewClientResolver(http.DefaultClient, newClientsTestStore(t))

	_, err := resolver.Resolve(context.Background(), "https://127.0.0.1/client.json", testMetadataSource)
	require.ErrorIs(t, err, ErrUnsafeClientMetadataURL)
}

func TestClientResolverRejectsLoopbackIPv6MetadataTarget(t *testing.T) {
	resolver := NewClientResolver(http.DefaultClient, newClientsTestStore(t))

	_, err := resolver.Resolve(context.Background(), "https://[::1]/client.json", testMetadataSource)
	require.ErrorIs(t, err, ErrUnsafeClientMetadataURL)
}

func TestClientResolverRejectsNonHTTPSClientID(t *testing.T) {
	resolver := NewClientResolver(http.DefaultClient, newClientsTestStore(t))

	_, err := resolver.Resolve(context.Background(), "http://client.example/client.json", testMetadataSource)
	require.ErrorIs(t, err, ErrUnsafeClientMetadataURL)
}

func TestClientResolverRejectsPrivateDNSResult(t *testing.T) {
	resolver := NewClientResolver(http.DefaultClient, newClientsTestStore(t))
	resolver.lookupIP = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.0.5")}, nil
	}

	_, err := resolver.Resolve(context.Background(), "https://internal.example/client.json", testMetadataSource)
	require.ErrorIs(t, err, ErrUnsafeClientMetadataURL)
}

func TestMetadataBudgetAppliesBeforeDNSButNotToKnownClients(t *testing.T) {
	store := newClientsTestStore(t)
	registerTestClient(t, store, testClientID, []string{testRedirect})
	resolver := NewClientResolver(http.DefaultClient, store)
	resolver.cacheClient(testMetadataClientID, cacheTestClient(testMetadataClientID))
	for range 10 {
		wait, err := store.AdmitMetadataFetch(t.Context(), testMetadataSource)
		require.NoError(t, err)
		require.Zero(t, wait)
	}
	resolver.lookupIP = func(context.Context, string) ([]net.IP, error) {
		t.Fatal("throttled request reached DNS")
		return nil, nil
	}
	_, err := resolver.Resolve(t.Context(), "https://other.example/metadata", testMetadataSource)
	var limited *metadataFetchLimited
	require.ErrorAs(t, err, &limited)
	require.Positive(t, limited.retryAfter)
	other := NewClientResolver(http.DefaultClient, store)
	other.lookupIP = func(context.Context, string) ([]net.IP, error) {
		return nil, context.DeadlineExceeded
	}
	_, err = other.Resolve(t.Context(), "https://other.example/metadata", netip.MustParseAddr("192.0.2.11"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	for _, id := range []string{testClientID, testMetadataClientID} {
		client, err := resolver.Resolve(t.Context(), id, testMetadataSource)
		require.NoError(t, err)
		require.Equal(t, id, client.ID)
	}
}

func TestClientResolverDeadlineIncludesDNS(t *testing.T) {
	resolver := NewClientResolver(&http.Client{Timeout: time.Second}, newClientsTestStore(t))
	resolver.lookupIP = func(ctx context.Context, _ string) ([]net.IP, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > time.Second {
			t.Error("DNS resolution must be within the configured outbound timeout")
		}
		return nil, context.DeadlineExceeded
	}
	_, err := resolver.Resolve(context.Background(), "https://client.example/client.json", testMetadataSource)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestClientNameByteLimit(t *testing.T) {
	store := newClientsTestStore(t)
	handler := NewRegistrationHandler(store, newClientsTestLimiter(t))
	client := validTestClient(testMetadataClientID, []string{testRedirect})
	client.Name = strings.Repeat("\u00e9", 128)
	body, err := json.Marshal(client)
	require.NoError(t, err)
	_, err = parseCIMDDocument(client.ID, body)
	require.NoError(t, err)

	client.Name += "x"
	body, err = json.Marshal(client)
	require.NoError(t, err)
	_, err = parseCIMDDocument(client.ID, body)
	require.ErrorIs(t, err, ErrClientMetadataInvalid)

	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewReader(body)))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "client_name")

	// Records issued before enforcement may remain in Redis for up to a day.
	client.ID = "old-registration"
	require.NoError(t, store.PutDynamicClient(t.Context(), client, dynamicClientTTL))
	_, err = NewClientResolver(http.DefaultClient, store).Resolve(t.Context(), client.ID, testMetadataSource)
	require.ErrorIs(t, err, ErrClientMetadataInvalid)
}

func TestRegistrationBoundsStoredClientMetadata(t *testing.T) {
	for _, tc := range []struct {
		name          string
		uri           string
		count, length int
	}{
		{"client URI", "https://example.com/" + strings.Repeat("a", 2048), 1, 1},
		{"redirect URI", "", 1, 2048},
		{"redirect count", "", 17, 1},
		{"total encoded size", "", 5, 1800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := validTestClient(testMetadataClientID, nil)
			client.URI = tc.uri
			for i := range tc.count {
				client.RedirectURIs = append(client.RedirectURIs, fmt.Sprintf("https://example.com/%d/%s", i, strings.Repeat("a", tc.length)))
			}
			body, err := json.Marshal(client)
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			NewRegistrationHandler(newClientsTestStore(t), newClientsTestLimiter(t))(rec, httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewReader(body)))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "invalid_client_metadata")
			_, err = parseCIMDDocument(client.ID, body)
			require.ErrorIs(t, err, ErrClientMetadataInvalid)
		})
	}
}

func TestMetadataUsesPublicCodeFlowDefaults(t *testing.T) {
	client, err := parseCIMDDocument(testMetadataClientID, []byte(`{"client_id":"https://client.example.com/client.json","client_name":"Desktop","redirect_uris":["http://127.0.0.1/callback"],"token_endpoint_auth_method":"none"}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"authorization_code"}, client.GrantTypes)
	assert.Equal(t, []string{"code"}, client.ResponseTypes)
}

func TestClientResolverRejectsLinkLocalDNSResult(t *testing.T) {
	resolver := NewClientResolver(http.DefaultClient, newClientsTestStore(t))
	resolver.lookupIP = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("169.254.1.1")}, nil
	}

	_, err := resolver.Resolve(context.Background(), "https://link-local.example/client.json", testMetadataSource)
	require.ErrorIs(t, err, ErrUnsafeClientMetadataURL)
}

func TestOnlyNativeLoopbackPortMayVary(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "[::1]"} {
		uris := []string{"http://" + host + "/callback"}
		assert.True(t, registeredRedirect(uris, "http://"+host+":53742/callback"))
		assert.False(t, registeredRedirect(uris, "http://"+host+":53742/other"))
		assert.False(t, registeredRedirect(uris, "http://"+host+":53742/callback?other=1"))
	}
	assert.False(t, registeredRedirect([]string{"https://client.example/callback"}, "https://client.example:8443/callback"))
	assert.ErrorIs(t, validateRedirectURI("https://client.example/callback#fragment"), ErrInvalidRedirectURI)
}

// TestClientResolverPinsConnectionToValidatedIPPreventingDNSRebinding is a
// regression test for a DNS-rebinding/TOCTOU gap: a naive implementation
// validates a hostname's resolved IP once (via lookupIP) but then lets the
// HTTP transport dial the request using its own, independent DNS
// resolution of the same hostname. Between those two lookups an attacker
// controlling the DNS answer for the client_id host can "rebind" it to a
// private/internal address, so the connection that is actually made is
// never the one that was validated.
//
// This test's stub transport records the host portion of every dial
// address it is asked to connect to (before honoring the test-only
// redirect-to-local-server behavior every other test in this file also
// relies on) and asserts it is exactly the validation-time IP -- never a
// live, second resolution of the hostname -- proving the resolver pins the
// real connection to the address it already proved public.
func TestClientResolverPinsConnectionToValidatedIPPreventingDNSRebinding(t *testing.T) {
	const validatedPublicIP = "203.0.113.10" // TEST-NET-3 (RFC 5737): public-looking, non-routable-in-practice.

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{"https://client.example/callback"}))
	}))
	defer server.Close()

	client := newLocalizedHTTPClient(t, server)
	transport := client.Transport.(*http.Transport)
	dialLocal := transport.DialContext
	var dialedHost string
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		dialedHost = host
		return dialLocal(ctx, network, addr)
	}

	resolver := NewClientResolver(client, newClientsTestStore(t))
	// If the transport re-resolved the hostname, the dialer above would
	// receive that hostname instead of the already validated address.
	resolver.lookupIP = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP(validatedPublicIP)}, nil
	}

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.Equal(t, validatedPublicIP, dialedHost,
		"the actual TCP connection must be pinned to the validated IP address, not a second, unvalidated resolution of the hostname")
}

func TestClientResolverRejectsMismatchedTLSHostname(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(t.Context(), "https://other.example/client.json", testMetadataSource)
	var hostnameError x509.HostnameError
	require.ErrorAs(t, err, &hostnameError)
}

// TestClientResolverFetchFailsWhenTransportCannotBePinned proves the
// resolver fails closed -- rather than silently fetching through an
// unpinned (and therefore DNS-rebindable) connection -- when it is given
// an *http.Client whose Transport is not an *http.Transport it can wrap.
func TestClientResolverFetchFailsWhenTransportCannotBePinned(t *testing.T) {
	unpinnable := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("RoundTrip must not be called: fetch must fail before attempting to use an unpinnable transport")
		return nil, nil
	})}

	resolver := NewClientResolver(unpinnable, newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), "https://client.example/client.json", testMetadataSource)
	require.ErrorIs(t, err, errTransportCannotBePinned)
}

// roundTripperFunc adapts a function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestClientResolverRejectsNonJSONContentType(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{"https://client.example/callback"}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrClientMetadataInvalid)
}

func TestClientResolverAcceptsJSONContentTypeWithCharsetParameter(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{"https://client.example/callback"}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	client, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.Equal(t, testMetadataClientID, client.ID)
}

func TestClientResolverAcceptsValidClientMetadataDocument(t *testing.T) {
	var requests int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{
			"https://client.example/callback",
			"http://127.0.0.1/callback",
		}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	client, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.Equal(t, testMetadataClientID, client.ID)
	assert.Equal(t, "Test Client", client.Name)
	assert.ElementsMatch(t, []string{"authorization_code", "refresh_token"}, client.GrantTypes)

	// A second Resolve within the 15-minute cache window must not issue a
	// second HTTP request.
	_, err = resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests))
}

func TestClientResolverRefetchesAfterCacheExpiry(t *testing.T) {
	var requests int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{"https://client.example/callback"}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.EqualValues(t, 1, atomic.LoadInt32(&requests))

	// Force the cached entry to have already expired instead of waiting
	// out the real 15-minute cache window.
	resolver.cacheMu.Lock()
	entry := resolver.cache[testMetadataClientID]
	entry.expiresAt = time.Now().Add(-time.Second)
	resolver.cache[testMetadataClientID] = entry
	resolver.cacheMu.Unlock()

	_, err = resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.EqualValues(t, 2, atomic.LoadInt32(&requests))
}

func TestClientResolverRejectsResponseOverSizeLimit(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxClientMetadataBytes+1))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrClientMetadataTooLarge)
}

func TestClientResolverRejectsRedirect(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://attacker.example/client.json", http.StatusFound)
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrClientMetadataRedirected)
}

func TestClientResolverNegotiatesHTTP2WithPinnedDialer(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			http.Error(w, "HTTP/2 required", http.StatusHTTPVersionNotSupported)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{"http://127.0.0.1/callback"}))
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	local := newLocalizedHTTPClient(t, server).Transport.(*http.Transport)
	transport := &http.Transport{DialContext: local.DialContext, TLSClientConfig: &tls.Config{
		RootCAs: local.TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12,
	}}
	resolver := NewClientResolver(&http.Client{Transport: transport}, newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP
	_, err := resolver.Resolve(t.Context(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
}

func TestClientResolverRejectsClientIDMismatch(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient("https://client.example/different.json", []string{"https://client.example/callback"}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrClientIDMismatch)
}

func TestCopilotCLIMetadataSupportsAuthorizationCodeAlongsideDeviceFlow(t *testing.T) {
	const clientID = "https://github.com/copilot/cli/client-metadata.json"
	document := []byte(`{
		"client_id":"https://github.com/copilot/cli/client-metadata.json",
		"client_name":"GitHub Copilot CLI",
		"redirect_uris":["http://127.0.0.1/","http://127.0.0.1/callback"],
		"grant_types":["authorization_code","refresh_token","urn:ietf:params:oauth:grant-type:device_code"],
		"response_types":["code"],
		"token_endpoint_auth_method":"none"
	}`)
	client, err := parseCIMDDocument(clientID, document)
	require.NoError(t, err)
	require.Equal(t, []string{"authorization_code", "refresh_token"}, client.GrantTypes)
	require.True(t, registeredRedirect(client.RedirectURIs, "http://127.0.0.1:53921/callback"))
	require.False(t, registeredRedirect(client.RedirectURIs, "http://127.0.0.1:53921/other"))

	// Registration requests, unlike published capabilities, must only ask
	// this server for grants it implements.
	handler := NewRegistrationHandler(newClientsTestStore(t), newClientsTestLimiter(t))
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewReader(document)))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "unsupported client grant_types")
}

func TestClientResolverRejectsUnsupportedGrantTypes(t *testing.T) {
	testCases := map[string][]string{
		"empty":                      {},
		"unsupported":                {"client_credentials"},
		"missing_authorization_code": {"refresh_token"},
	}

	for name, grantTypes := range testCases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				client := validTestClient(testMetadataClientID, []string{"https://client.example/callback"})
				client.GrantTypes = grantTypes
				_ = json.NewEncoder(w).Encode(client)
			}))
			defer server.Close()

			resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
			resolver.lookupIP = publicLookupIP

			_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
			require.ErrorIs(t, err, ErrUnsupportedGrantType)
		})
	}
}

func TestClientResolverRejectsUnsupportedResponseTypes(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		client := validTestClient(testMetadataClientID, []string{"https://client.example/callback"})
		client.ResponseTypes = []string{"token"}
		_ = json.NewEncoder(w).Encode(client)
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrUnsupportedResponseType)
}

func TestClientResolverRejectsUnsupportedAuthMethod(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		client := validTestClient(testMetadataClientID, []string{"https://client.example/callback"})
		client.TokenEndpointAuthMethod = "client_secret_basic"
		_ = json.NewEncoder(w).Encode(client)
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrUnsupportedAuthMethod)
}

func TestClientResolverRejectsNonLoopbackHTTPRedirectURI(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{"http://attacker.example/callback"}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	_, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.ErrorIs(t, err, ErrInvalidRedirectURI)
}

func TestClientResolverAllowsLoopbackHTTPRedirectURI(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(validTestClient(testMetadataClientID, []string{
			"http://127.0.0.1:51820/callback",
			"http://localhost:51820/callback",
		}))
	}))
	defer server.Close()

	resolver := NewClientResolver(newLocalizedHTTPClient(t, server), newClientsTestStore(t))
	resolver.lookupIP = publicLookupIP

	client, err := resolver.Resolve(context.Background(), testMetadataClientID, testMetadataSource)
	require.NoError(t, err)
	assert.Contains(t, client.RedirectURIs, "http://127.0.0.1:51820/callback")
	assert.Contains(t, client.RedirectURIs, "http://localhost:51820/callback")
}

func TestClientResolverResolvesDynamicallyRegisteredClient(t *testing.T) {
	store := newClientsTestStore(t)
	require.NoError(t, store.PutDynamicClient(context.Background(), Client{
		ID:                      "dcr-opaque-client-id",
		Name:                    "DCR Client",
		RedirectURIs:            []string{"https://client.example/callback"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	}, dynamicClientTTL))

	resolver := NewClientResolver(http.DefaultClient, store)

	client, err := resolver.Resolve(context.Background(), "dcr-opaque-client-id", testMetadataSource)
	require.NoError(t, err)
	assert.Equal(t, "DCR Client", client.Name)
}

func TestClientResolverResolveUnknownDynamicClientNotFound(t *testing.T) {
	resolver := NewClientResolver(http.DefaultClient, newClientsTestStore(t))

	_, err := resolver.Resolve(context.Background(), "never-registered", testMetadataSource)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestRegistrationHandlerCreatesClientAndReturns201(t *testing.T) {
	store := newClientsTestStore(t)
	handler := NewRegistrationHandler(store, newClientsTestLimiter(t))

	requestBody := `{
		"client_name": "Test Client",
		"redirect_uris": ["https://client.example/callback"],
		"grant_types": ["authorization_code", "refresh_token"],
		"response_types": ["code"],
		"token_endpoint_auth_method": "none"
	}`

	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(requestBody))
	rec := httptest.NewRecorder()
	handler(rec, req)

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var created Client
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.NotEmpty(t, created.ID)
	assert.Equal(t, "Test Client", created.Name)
	assert.ElementsMatch(t, []string{"authorization_code", "refresh_token"}, created.GrantTypes)

	stored, err := store.GetDynamicClient(context.Background(), created.ID)
	require.NoError(t, err)
	assert.Equal(t, created, stored)
}

func TestRegistrationHandlerStoresRecordFor24Hours(t *testing.T) {
	miniredisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: miniredisServer.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	store := NewRedisStore(redisClient)

	handler := NewRegistrationHandler(store, newClientsTestLimiter(t))
	requestBody := `{
		"client_name": "Test Client",
		"redirect_uris": ["https://client.example/callback"],
		"grant_types": ["authorization_code"],
		"response_types": ["code"],
		"token_endpoint_auth_method": "none"
	}`

	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(requestBody))
	rec := httptest.NewRecorder()
	handler(rec, req)
	require.Equal(t, http.StatusCreated, rec.Code)

	keys := miniredisServer.Keys()
	require.Len(t, keys, 1)
	assert.True(t, strings.HasPrefix(keys[0], "httpsms:mcp:oauth:client:"))

	ttl := miniredisServer.TTL(keys[0])
	assert.Greater(t, ttl, 23*time.Hour)
	assert.LessOrEqual(t, ttl, 24*time.Hour)
}

func TestRegistrationHandlerRejectsInvalidMetadata(t *testing.T) {
	handler := NewRegistrationHandler(newClientsTestStore(t), newClientsTestLimiter(t))

	requestBody := `{"client_name": "Missing Redirect URIs"}`
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(requestBody))
	rec := httptest.NewRecorder()
	handler(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)

	var body registrationError
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "invalid_client_metadata", body.Error)
}

func TestRegistrationHandlerRejectsMalformedJSON(t *testing.T) {
	handler := NewRegistrationHandler(newClientsTestStore(t), newClientsTestLimiter(t))

	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader("not json"))
	rec := httptest.NewRecorder()
	handler(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestRegistrationHandlerRejectsNonPOST(t *testing.T) {
	handler := NewRegistrationHandler(newClientsTestStore(t), newClientsTestLimiter(t))

	req := httptest.NewRequest(http.MethodGet, "/oauth/register", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

// TestRegistrationHandlerResponsesAreNeverCached asserts every Dynamic
// Client Registration response -- success or error -- forbids caching. A
// registration response carries the freshly assigned client_id and the
// metadata this server will honour for it, and must never be served from a
// shared cache to a different registrant.
func TestRegistrationHandlerResponsesAreNeverCached(t *testing.T) {
	handler := NewRegistrationHandler(newClientsTestStore(t), newClientsTestLimiter(t))

	validBody := `{
		"client_name": "Test Client",
		"redirect_uris": ["https://client.example/callback"],
		"grant_types": ["authorization_code"],
		"response_types": ["code"],
		"token_endpoint_auth_method": "none"
	}`

	tests := []struct {
		name       string
		request    *http.Request
		wantStatus int
	}{
		{
			name:       "created",
			request:    httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(validBody)),
			wantStatus: http.StatusCreated,
		},
		{
			name:       "invalid metadata",
			request:    httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"no redirects"}`)),
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "wrong method",
			request:    httptest.NewRequest(http.MethodGet, "/oauth/register", nil),
			wantStatus: http.StatusMethodNotAllowed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler(rec, test.request)

			require.Equal(t, test.wantStatus, rec.Code)
			assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		})
	}
}

func TestIsPublicIPRejectsNonPublicRanges(t *testing.T) {
	testCases := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.1.1",
		"224.0.0.1",
		"0.0.0.0",
		"100.64.0.1",
	}

	for _, raw := range testCases {
		t.Run(raw, func(t *testing.T) {
			assert.False(t, isPublicIP(net.ParseIP(raw)), "%s must not be treated as public", raw)
		})
	}
}

func TestIsPublicIPAcceptsPublicAddress(t *testing.T) {
	assert.True(t, isPublicIP(net.ParseIP("93.184.216.34")))
}
