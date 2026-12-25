package handlers

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/middlewares"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/gofiber/fiber/v3"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestStripePendingDeletionConflict(t *testing.T) {
	logger := &messageThreadHandlerNoopLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	db, err := gorm.Open(gormlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.StripeBilling{}))
	require.NoError(t, db.Create(&entities.User{ID: "user", SubscriptionName: "free"}).Error)
	require.NoError(t, db.Create(&entities.StripeBilling{UserID: "user", CustomerID: "cus_1", AttemptID: "attempt", Pending: true}).Error)
	repo := repositories.NewStripeBillingRepository(logger, tracer, db, nil)
	stripe, err := services.NewStripeService(logger, tracer, repo, services.StripeConfig{})
	require.NoError(t, err)
	users := services.NewUserService(logger, tracer, repositories.NewGormUserRepository(logger, tracer, nil, db, nil), nil, nil, nil, nil, nil, nil, nil, stripe, nil)
	app := fiber.New()
	NewUserHandler(logger, tracer, nil, users).RegisterRoutes(app, func(c fiber.Ctx) error {
		c.Locals(middlewares.ContextKeyAuthUserID, entities.AuthContext{ID: "user", Email: "user@example.org"})
		return c.Next()
	})
	resp, err := app.Test(httptest.NewRequest("DELETE", "/v1/users/me", nil))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, fiber.StatusConflict, resp.StatusCode, string(body))
	require.Contains(t, strings.ToLower(string(body)), "billing")
	require.Contains(t, strings.ToLower(string(body)), "retry")

	renews := time.Now().UTC().AddDate(0, 1, 0)
	require.NoError(t, db.Model(&entities.User{}).Where("id = ?", "user").Updates(map[string]any{
		"subscription_id": "sub_active", "subscription_name": "5k-monthly", "subscription_renews_at": renews,
	}).Error)
	resp, err = app.Test(httptest.NewRequest("DELETE", "/v1/users/me", nil))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, fiber.StatusConflict, resp.StatusCode, "active Stripe subscriptions must return a billing conflict")
}

func TestStripeRoutes(t *testing.T) {
	logger := &messageThreadHandlerNoopLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	s, err := services.NewStripeService(logger, tracer, nil, services.StripeConfig{})
	require.NoError(t, err)
	app := fiber.New()
	h := NewStripeHandler(logger, tracer, s)
	h.RegisterEventRoute(app)
	app.Use(func(c fiber.Ctx) error {
		if c.Get("X-Test-User") != "" {
			c.Locals(middlewares.ContextKeyAuthUserID, entities.AuthContext{ID: "user", Email: "user@example.org"})
		}
		return c.Next()
	})
	h.RegisterRoutes(app, middlewares.Authenticated(tracer, nil))
	for _, tc := range []struct {
		method, path, body string
		auth               bool
		code               int
	}{
		{"GET", "/stripe/status", "", false, 401},
		{"GET", "/stripe/invoices", "", false, 401},
		{"POST", "/stripe/portal", "", false, 401},
		{"POST", "/stripe/checkout", "", false, 401},
		{"GET", "/stripe/status", "", true, 200},
		{"GET", "/stripe/invoices", "", true, 403},
		{"POST", "/stripe/checkout", "{", true, 400},
		{"POST", "/stripe/checkout", `{"plan":"5k-monthly"}`, true, 403},
		{"POST", "/stripe/portal", "", true, 403},
		{"POST", "/stripe/event", "{}", false, 403},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		if tc.auth {
			req.Header.Set("X-Test-User", "owner")
		}
		resp, err := app.Test(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, tc.code, resp.StatusCode, string(body))
		if tc.code == 200 {
			require.Contains(t, string(body), `"data":{"enabled":false,"portal":false,"pending":false,"checkout":false}`)
		}
	}
}
