package handlers

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/middlewares"
	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func TestStripeRoutes(t *testing.T) {
	t.Setenv("STRIPE_SANDBOX", "")
	logger := &messageThreadHandlerNoopLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	s, err := services.NewStripeService(logger, tracer, nil)
	require.NoError(t, err)
	app := fiber.New()
	h := NewStripeHandler(logger, tracer, s)
	app.Post("/stripe/event", h.Event)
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
		{"GET", "/v1/billing/stripe", "", false, 401},
		{"POST", "/v1/billing/stripe/portal", "", false, 401},
		{"POST", "/v1/billing/stripe/checkout", "", false, 401},
		{"GET", "/v1/billing/stripe", "", true, 200},
		{"POST", "/v1/billing/stripe/checkout", "{", true, 400},
		{"POST", "/v1/billing/stripe/checkout", `{"plan":"pro-monthly"}`, true, 403},
		{"POST", "/v1/billing/stripe/portal", "", true, 403},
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
			require.Contains(t, string(body), `"data":{"enabled":false,"portal":false,"pending":false}`)
		}
	}
}
