package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/httpsms/pkg/validators"
	"github.com/NdoleStudio/lemonsqueezy-go"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func TestLemonsqueezySubscriptionMigratedEvent(t *testing.T) {
	const secret = "fixture"
	logger := &messageThreadHandlerNoopLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	client := lemonsqueezy.New(lemonsqueezy.WithSigningSecret(secret))
	users := services.NewUserService(logger, tracer, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	app := fiber.New()
	NewLemonsqueezyHandler(
		logger, tracer,
		services.NewLemonsqueezyService(logger, tracer, nil, nil, users),
		validators.NewLemonsqueezyHandlerValidator(logger, tracer, client),
	).RegisterRoutes(app)

	for _, tc := range []struct {
		name, body string
		code       int
	}{
		{
			"simulated events have no Stripe IDs",
			`{"meta":{"event_name":"subscription_migrated","migration":{"stripe_subscription_id":null,"stripe_customer_id":null}},"data":{"id":"4","attributes":{"status":"active","test_mode":true}}}`,
			fiber.StatusNoContent,
		},
		{
			"live events must identify the Stripe records",
			`{"meta":{"event_name":"subscription_migrated","migration":{"stripe_subscription_id":null,"stripe_customer_id":null}},"data":{"id":"4","attributes":{"status":"expired","test_mode":false}}}`,
			fiber.StatusInternalServerError,
		},
		{
			"events received while Stripe is unavailable are retried",
			`{"meta":{"event_name":"subscription_migrated","migration":{"stripe_subscription_id":"sub_1","stripe_customer_id":"cus_1"}},"data":{"id":"4","attributes":{"status":"expired","test_mode":false}}}`,
			fiber.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write([]byte(tc.body))
			request := httptest.NewRequest(fiber.MethodPost, "/lemonsqueezy/event", strings.NewReader(tc.body))
			request.Header.Set("X-Event-Name", "subscription_migrated")
			request.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
			response, err := app.Test(request)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, tc.code, response.StatusCode)
		})
	}
}
