package di

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/httpclient"
	"github.com/NdoleStudio/httpsms/pkg/middlewares"
	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/gofiber/fiber/v3"
	"github.com/klauspost/compress/zstd"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMCPUsersShareAuthCacheWithoutSharingCredentialKeys(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("MCP_AUTH_ISSUER", "https://mcp.example.test")
	container := NewLiteContainer()
	t.Cleanup(container.UserRistrettoCache().Close)
	db, err := gorm.Open(gormlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	container.db = db
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.PhoneAPIKey{}))
	require.NoError(t, db.Create(&entities.User{ID: "owner", Email: "owner@example.test", APIKey: "fixture"}).Error)

	ctx := t.Context()
	users := container.MCPUserCache()
	identity, err := users.Load(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, entities.UserID("owner"), identity.ID)
	_, err = container.UserRepository().LoadAuthContext(ctx, "mcp:owner")
	require.Error(t, err)
	_, err = container.PhoneAPIKeyRepository().LoadAuthContext(ctx, "mcp:owner")
	require.Error(t, err)

	require.NoError(t, db.Model(&entities.User{}).Where("id = ?", "owner").Update("email", "updated@example.test").Error)
	container.UserRistrettoCache().Clear()
	identity, err = users.Load(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, "updated@example.test", identity.Email)
}

func TestAxiomFatalFlushesBeforeExit(t *testing.T) {
	type record struct {
		Level string `json:"level"`
		Error string `json:"error"`
	}
	delivered := make(chan record, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, err := zstd.NewReader(r.Body)
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer reader.Close()
		var event record
		if assert.NoError(t, json.NewDecoder(reader).Decode(&event)) {
			delivered <- event
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)
	t.Setenv("AXIOM_URL", server.URL)
	t.Setenv("AXIOM_TOKEN", "xaat-test")
	t.Setenv("AXIOM_DATASET_EVENTS", "test")
	originalExit := zerolog.FatalExitFunc
	t.Cleanup(func() { zerolog.FatalExitFunc = originalExit })
	exited := false
	zerolog.FatalExitFunc = func() {
		exited = true
		select {
		case event := <-delivered:
			assert.Equal(t, record{Level: "fatal", Error: "startup failed"}, event)
		default:
			t.Error("process exited before Axiom received the fatal event")
		}
	}
	container := &Container{logger: telemetry.NewZerologLogger("", nil, axiomLogger(0), nil)}
	container.logger.Fatal(errors.New("startup failed"))
	require.True(t, exited)
}

func TestStripeMode(t *testing.T) {
	t.Setenv("STRIPE_SANDBOX", "true")
	t.Setenv("ENV", "local")
	t.Setenv("STRIPE_MODE", "disabled")
	require.False(t, stripeConfig().Enabled())
	t.Setenv("STRIPE_MODE", "sandbox")
	require.True(t, stripeConfig().Enabled())
	t.Setenv("ENV", "production")
	require.False(t, stripeConfig().Enabled())
	t.Setenv("STRIPE_MODE", "live")
	require.True(t, stripeConfig().Enabled())
	t.Setenv("ENV", "local")
	require.False(t, stripeConfig().Enabled())
}

func TestRateLimitDisabledDoesNotInitializeResources(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	container := NewLiteContainer()
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.Locals(middlewares.ContextKeyAuthUserID, entities.AuthContext{ID: "user", Email: "user@example.com"})
		return c.Next()
	})
	app.Use(container.AuthenticatedMiddleware())
	app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(http.StatusOK) })
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Nil(t, container.rateLimitService)
	require.Nil(t, container.rateLimitMiddleware)
	require.Nil(t, container.rateLimitRedisClient)
}

func TestRateLimitRedisClusterPreservesPoolLimits(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("REDIS_URL", "redis://localhost:6379?max_active_conns=8&max_idle_conns=4&max_concurrent_dials=2")
	container := NewLiteContainer()
	container.RateLimitService()
	t.Cleanup(container.Close)

	options := container.rateLimitRedisCluster.Options()
	assert.Equal(t, 8, options.MaxActiveConns)
	assert.Equal(t, 4, options.MaxIdleConns)
	assert.Equal(t, 2, options.MaxConcurrentDials)
}

func redirectedRateLimiter(t *testing.T, redirect string) (*services.RateLimitService, *miniredis.Miniredis) {
	t.Helper()
	seed, owner := miniredis.RunT(t), miniredis.RunT(t)
	seed.RequireAuth("test")
	owner.RequireAuth("test")
	seed.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
		if cmd != "EVAL" {
			return false
		}
		peer.WriteError(redirect + " 2026 " + owner.Addr())
		return true
	})
	t.Setenv("ENV", "local")
	t.Setenv("REDIS_URL", "redis://:test@"+seed.Addr())
	container := NewLiteContainer()
	limiter := container.RateLimitService()
	t.Cleanup(container.Close)
	return limiter, owner
}

func TestRateLimitRedisFollowsRedirectAndEnforcesBudget(t *testing.T) {
	for _, redirect := range []string{"MOVED", "ASK"} {
		t.Run(redirect, func(t *testing.T) {
			limiter, owner := redirectedRateLimiter(t, redirect)
			var asking sync.Map
			var executions atomic.Int32
			owner.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
				switch cmd {
				case "ASKING":
					// Redis grants permission for one command on this connection.
					asking.Store(peer, true)
					peer.WriteInline("OK")
					return true
				case "EVAL":
					if _, ok := asking.LoadAndDelete(peer); redirect == "ASK" && !ok {
						peer.WriteError("ERR missing ASKING")
						return true
					}
					executions.Add(1)
				}
				return false
			})

			allowed, _, err := limiter.Allow(t.Context(), "user", entities.SubscriptionNameFree, 600)
			require.NoError(t, err)
			require.True(t, allowed)
			require.Equal(t, int32(1), executions.Load())
			allowed, retryAfter, err := limiter.Allow(t.Context(), "user", entities.SubscriptionNameFree, 401)
			require.NoError(t, err)
			require.False(t, allowed)
			require.Positive(t, retryAfter)
			require.Equal(t, int32(2), executions.Load())
			count, err := owner.Get("user_rate_limit:hourly:user")
			require.NoError(t, err)
			require.Equal(t, "600", count)
		})
	}
}

func TestRateLimitRedisDoesNotReplayAfterLostClusterReply(t *testing.T) {
	limiter, owner := redirectedRateLimiter(t, "MOVED")
	var attempts atomic.Int32
	owner.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
		if cmd != "EVAL" {
			return false
		}
		attempts.Add(1)
		peer.Close()
		return true
	})

	allowed, _, err := limiter.Allow(t.Context(), "user", entities.SubscriptionNameFree, 1)
	require.Error(t, err)
	require.True(t, allowed)
	require.Equal(t, int32(1), attempts.Load())
}

func TestRateLimitRedisClientBoundsStalledConnections(t *testing.T) {
	t.Setenv("ENV", "local")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		connection, err := listener.Accept()
		if err == nil {
			accepted <- connection
		}
	}()
	t.Cleanup(func() {
		select {
		case connection := <-accepted:
			connection.Close()
		case <-time.After(time.Second):
		}
	})
	t.Setenv("REDIS_URL", "redis://"+listener.Addr().String())
	container := NewLiteContainer()
	container.RateLimitService()
	t.Cleanup(container.Close)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	err = container.rateLimitRedisClient.Ping(ctx).Err()
	require.Error(t, err)
	require.Less(t, time.Since(start), 1500*time.Millisecond)
}

func TestUserURLClientsOnlyReachPrivateNetworksWhenAllowed(t *testing.T) {
	t.Setenv("ENV", "local")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()

	for _, test := range []struct {
		setting  string
		requests int
	}{
		{setting: "", requests: 0},
		{setting: "true", requests: 2},
	} {
		t.Run("setting="+test.setting, func(t *testing.T) {
			t.Setenv("OUTBOUND_HTTP_ALLOW_PRIVATE_NETWORKS", test.setting)
			requests = 0
			container := NewLiteContainer()

			for _, client := range []*http.Client{
				container.SSRFSafeHTTPClient("test"),
				container.SSRFSafeRetryHTTPClient("test_retry"),
			} {
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
				require.NoError(t, err)
				response, err := client.Do(request)
				if err == nil {
					require.NoError(t, response.Body.Close())
				}
			}

			assert.Equal(t, test.requests, requests)
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (fn roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestSSRFSafeHTTPClientChecksRedirectDestination(t *testing.T) {
	t.Setenv("ENV", "local")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()

	client := NewLiteContainer().SSRFSafeHTTPClient("test")
	transport := client.Transport
	client.Transport = roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "public.example.com" {
			return &http.Response{
				StatusCode: http.StatusTemporaryRedirect,
				Header:     http.Header{"Location": {server.URL}},
				Body:       http.NoBody,
				Request:    request,
			}, nil
		}
		return transport.RoundTrip(request)
	})

	response, err := client.Post("https://public.example.com", "application/json", strings.NewReader("{}"))
	if err == nil {
		_ = response.Body.Close()
	}

	require.ErrorIs(t, err, httpclient.ErrNonPublicAddress)
	assert.Zero(t, requests)
}

func TestPhoneNotificationClientsMapsConfiguredTransports(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("FCM_ENDPOINT", "http://localhost")

	clients := NewLiteContainer().PhoneNotificationClients()

	require.Len(t, clients, 2)
	assert.IsType(t, &services.EmulatorFCMClient{}, clients[entities.NotificationTransportFCM])
	httpSender, ok := clients[entities.NotificationTransportHTTP].(*services.HTTPNotificationSender)
	require.True(t, ok)
	client := reflect.ValueOf(httpSender).Elem().FieldByName("client").Elem()
	transport := client.FieldByName("Transport").Elem()

	assert.Equal(t, "*otelroundtripper.otelRoundTripper", transport.Type().String())
}
