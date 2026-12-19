package handlers

import (
	"encoding/json"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/services"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/gofiber/fiber/v3"
)

type StripeHandler struct {
	handler
	logger  telemetry.Logger
	tracer  telemetry.Tracer
	service *services.StripeService
}

func NewStripeHandler(logger telemetry.Logger, tracer telemetry.Tracer, service *services.StripeService) *StripeHandler {
	return &StripeHandler{logger: logger.WithService("StripeHandler"), tracer: tracer, service: service}
}

func (h *StripeHandler) RegisterRoutes(router fiber.Router, middlewares ...fiber.Handler) {
	h.register(router, fiber.MethodGet, "/v1/billing/stripe", middlewares, h.status)
	h.register(router, fiber.MethodPost, "/v1/billing/stripe/checkout", middlewares, h.checkout)
	h.register(router, fiber.MethodPost, "/v1/billing/stripe/portal", middlewares, h.portal)
}

func (h *StripeHandler) status(c fiber.Ctx) error {
	ctx, span := h.tracer.StartFromFiberCtx(c)
	defer span.End()
	status, err := h.service.Status(ctx, h.userIDFomContext(c))
	if err != nil {
		return h.failure(c, err)
	}
	return h.responseOK(c, "Stripe availability", status)
}

func (h *StripeHandler) checkout(c fiber.Ctx) error {
	ctx, span := h.tracer.StartFromFiberCtx(c)
	defer span.End()
	var request struct {
		Plan entities.SubscriptionName `json:"plan"`
	}
	if err := json.Unmarshal(c.Body(), &request); err != nil {
		return h.responseBadRequest(c, services.ErrStripePlan)
	}
	url, err := h.service.Checkout(ctx, h.userIDFomContext(c), request.Plan)
	if err != nil {
		return h.failure(c, err)
	}
	return h.responseOK(c, "Stripe checkout", url)
}

func (h *StripeHandler) portal(c fiber.Ctx) error {
	ctx, span := h.tracer.StartFromFiberCtx(c)
	defer span.End()
	url, err := h.service.Portal(ctx, h.userIDFomContext(c))
	if err != nil {
		return h.failure(c, err)
	}
	return h.responseOK(c, "Stripe billing portal", url)
}

func (h *StripeHandler) Event(c fiber.Ctx) error {
	ctx, span := h.tracer.StartFromFiberCtx(c)
	defer span.End()
	if err := h.service.Event(ctx, c.BodyRaw(), c.Get("Stripe-Signature")); err != nil {
		return h.failure(c, err)
	}
	return h.responseNoContent(c, "Stripe event processed")
}

func (h *StripeHandler) failure(c fiber.Ctx, err error) error {
	code := fiber.StatusBadRequest
	cause := stacktrace.RootCause(err)
	switch cause {
	case services.ErrStripeEvent, services.ErrStripePlan:
	case services.ErrStripeConfiguration:
		code = fiber.StatusUnprocessableEntity
	case services.ErrStripePending:
		code = fiber.StatusConflict
	case services.ErrStripeUnavailable:
		code = fiber.StatusForbidden
	default:
		h.logger.Error(err)
		return h.responseInternalServerError(c)
	}
	return c.Status(code).JSON(fiber.Map{"status": "error", "message": cause.Error()})
}
