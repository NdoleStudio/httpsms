package middlewares

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel/attribute"
)

const rateLimitCostCap = 200

const subscriptionPlanKey = "subscription.plan"

// SubscriptionPlanMetricAttributes labels HTTP responses when the rate limiter knows the user's plan.
func SubscriptionPlanMetricAttributes(c fiber.Ctx) []attribute.KeyValue {
	plan, ok := c.Locals(subscriptionPlanKey).(entities.SubscriptionName)
	if !ok || plan == "" {
		return nil
	}
	return []attribute.KeyValue{attribute.String(subscriptionPlanKey, string(plan))}
}

type rateLimitCounter interface {
	Allow(context.Context, entities.UserID, entities.SubscriptionName, int) (bool, time.Duration, error)
}

// RateLimit enforces hourly per-user budgets after authentication and before handlers.
func RateLimit(
	tracer telemetry.Tracer,
	logger telemetry.Logger,
	service rateLimitCounter,
	users rateLimitUserLoader,
	excludePaths []string,
) fiber.Handler {
	middleware := &rateLimitMiddleware{
		tracer:       tracer,
		logger:       logger.WithService("middlewares.RateLimit"),
		counter:      service,
		plans:        newRateLimitPlans(users),
		excludePaths: excludePaths,
	}
	return middleware.handle
}

type rateLimitMiddleware struct {
	tracer       telemetry.Tracer
	logger       telemetry.Logger
	counter      rateLimitCounter
	plans        *rateLimitPlans
	excludePaths []string
}

func (m *rateLimitMiddleware) handle(c fiber.Ctx) error {
	if m.excludes(c.Path()) {
		return c.Next()
	}

	ctx, span, logger := m.tracer.StartFromFiberCtxWithLogger(c, m.logger, "middlewares.RateLimit")
	defer span.End()

	user, ok := c.Locals(ContextKeyAuthUserID).(entities.AuthContext)
	if !ok || user.IsNoop() {
		return c.Next()
	}

	plan, err := m.plans.forUser(ctx, user.ID)
	if err != nil {
		logger.Error(err)
		return c.Next()
	}
	c.Locals(subscriptionPlanKey, plan)

	allowed, retryAfter, err := m.counter.Allow(ctx, user.ID, plan, rateLimitCost(c))
	if err != nil {
		logger.Error(err)
		return c.Next()
	}
	if allowed {
		return c.Next()
	}

	logger.WithString("user_id", string(user.ID)).WithString("plan", string(plan)).Info("hourly API rate limit exceeded")
	return rateLimitExceeded(c, retryAfter)
}

func (m *rateLimitMiddleware) excludes(path string) bool {
	for _, excluded := range m.excludePaths {
		if path == excluded || strings.HasPrefix(path, excluded+"/") {
			return true
		}
	}
	return false
}

func rateLimitCost(c fiber.Ctx) int {
	if c.Method() != fiber.MethodGet {
		return 1
	}
	var page struct {
		Limit string `query:"limit"`
	}
	if err := c.Bind().Query(&page); err != nil {
		return 1
	}
	limit, err := strconv.Atoi(page.Limit)
	if err != nil {
		return 1
	}
	return max(1, min(limit, rateLimitCostCap))
}

func rateLimitExceeded(c fiber.Ctx, retryAfter time.Duration) error {
	seconds := max(1, int((retryAfter+time.Second-1)/time.Second))
	c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
	return c.Status(fiber.StatusTooManyRequests).JSON(fiber.Map{
		"status":  "error",
		"message": "Hourly API rate limit exceeded. Try again after the time indicated by Retry-After.",
	})
}
