package services

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/repositories"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/lemonsqueezy-go"
	"github.com/NdoleStudio/stacktrace"
)

// LemonsqueezyService is responsible for managing lemonsqueezy events
type LemonsqueezyService struct {
	service
	logger          telemetry.Logger
	tracer          telemetry.Tracer
	eventDispatcher *EventDispatcher
	userRepository  repositories.UserRepository
	users           *UserService
}

// LemonsqueezyMigrationRequest is the subscription_migrated webhook. The
// lemonsqueezy-go client does not expose its Stripe IDs.
type LemonsqueezyMigrationRequest struct {
	Meta struct {
		TestMode  bool `json:"test_mode"`
		Migration struct {
			StripeSubscriptionID string `json:"stripe_subscription_id"`
			StripeCustomerID     string `json:"stripe_customer_id"`
		} `json:"migration"`
	} `json:"meta"`
	Data struct {
		ID         string `json:"id"`
		Attributes struct {
			TestMode bool `json:"test_mode"`
		} `json:"attributes"`
	} `json:"data"`
}

// NewLemonsqueezyService creates a new LemonsqueezyService
func NewLemonsqueezyService(
	logger telemetry.Logger,
	tracer telemetry.Tracer,
	repository repositories.UserRepository,
	eventDispatcher *EventDispatcher,
	users *UserService,
) (s *LemonsqueezyService) {
	return &LemonsqueezyService{
		logger:          logger.WithService(fmt.Sprintf("%T", s)),
		tracer:          tracer,
		userRepository:  repository,
		eventDispatcher: eventDispatcher,
		users:           users,
	}
}

// GetUserID gets the user ID from the request
func (service *LemonsqueezyService) GetUserID(ctx context.Context, request *lemonsqueezy.WebhookRequestSubscription) (entities.UserID, error) {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	userID, ok := request.Meta.CustomData["user_id"].(string)
	if ok {
		return entities.UserID(userID), nil
	}

	ctxLogger.Info(fmt.Sprintf("user_id not found in request meta data. Searching via email [%s]", request.Data.Attributes.UserEmail))
	user, err := service.userRepository.LoadByEmail(ctx, request.Data.Attributes.UserEmail)
	if err != nil {
		return "", service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load user with email [%s]", request.Data.Attributes.UserEmail))
	}

	return user.ID, nil
}

// HandleSubscriptionCreatedEvent handles the subscription_created lemonsqueezy event
func (service *LemonsqueezyService) HandleSubscriptionCreatedEvent(ctx context.Context, source string, request *lemonsqueezy.WebhookRequestSubscription) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	userID, err := service.GetUserID(ctx, request)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot get user ID for subscription created event with ID [%s]", request.Data.ID)
	}

	payload := &events.UserSubscriptionCreatedPayload{
		UserID:                userID,
		SubscriptionCreatedAt: request.Data.Attributes.CreatedAt,
		SubscriptionID:        request.Data.ID,
		SubscriptionName:      service.subscriptionName(request.Data.Attributes.VariantName),
		SubscriptionRenewsAt:  request.Data.Attributes.RenewsAt,
		SubscriptionStatus:    request.Data.Attributes.Status,
	}

	// The async listener only logs conflicts. During coexistence, let Lemon
	// retry the webhook instead of acknowledging a purchase we couldn't apply.
	if service.users.tracksStripeBilling() {
		current, err := service.verifySubscription(ctx, request)
		if err != nil {
			return err
		}
		return service.startVerifiedSubscription(ctx, current, payload)
	}

	event, err := service.createEvent(events.UserSubscriptionCreated, source, payload)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot create [%s] event for user [%s]", events.UserSubscriptionCreated, payload.UserID)
	}

	if err = service.eventDispatcher.Dispatch(ctx, event); err != nil {
		return stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", events.UserSubscriptionCreated, payload.UserID)
	}
	ctxLogger.Info(fmt.Sprintf("[%s] subscription [%s] created for user [%s]", payload.SubscriptionName, payload.SubscriptionID, payload.UserID))
	return nil
}

func (service *LemonsqueezyService) verifySubscription(ctx context.Context, request *lemonsqueezy.WebhookRequestSubscription) (*lemonsqueezy.Subscription, error) {
	current, _, err := service.users.lemonsqueezyClient.Subscriptions.Get(ctx, request.Data.ID)
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot verify Lemon subscription [%s]", request.Data.ID)
	}
	attributes := &current.Data.Attributes
	if current.Data.ID != request.Data.ID || attributes.CustomerID != request.Data.Attributes.CustomerID ||
		attributes.StoreID != request.Data.Attributes.StoreID || attributes.TestMode != request.Data.Attributes.TestMode {
		return nil, stacktrace.NewErrorf("Lemon subscription ownership mismatch for [%s]", request.Data.ID)
	}
	return attributes, nil
}

func (service *LemonsqueezyService) startVerifiedSubscription(ctx context.Context, current *lemonsqueezy.Subscription, payload *events.UserSubscriptionCreatedPayload) error {
	switch current.Status {
	case "expired":
		return nil
	case "unpaid":
		// Later updates require the creation event to have bound the ID.
		return stacktrace.NewErrorf("Lemon subscription [%s] is unpaid; retry after payment recovery", payload.SubscriptionID)
	case "cancelled":
		if current.EndsAt == nil || !current.EndsAt.After(time.Now()) {
			return nil
		}
		payload.SubscriptionEndsAt = current.EndsAt
	case "active", "on_trial", "past_due":
	default:
		return stacktrace.NewErrorf("cannot start Lemon subscription [%s] in state [%s]", payload.SubscriptionID, current.Status)
	}
	payload.SubscriptionName = service.subscriptionName(current.VariantName)
	if payload.SubscriptionName == entities.SubscriptionNameFree {
		return stacktrace.NewErrorf("cannot resolve current Lemon plan for [%s]", payload.SubscriptionID)
	}
	payload.SubscriptionRenewsAt = current.RenewsAt
	payload.SubscriptionStatus = current.Status
	if err := service.users.StartSubscription(ctx, payload); err != nil {
		return stacktrace.Propagatef(err, "cannot start Lemon subscription for user [%s]", payload.UserID)
	}
	return nil
}

// HandleSubscriptionCanceledEvent handles the subscription_cancelled lemonsqueezy event
func (service *LemonsqueezyService) HandleSubscriptionCanceledEvent(ctx context.Context, source string, request *lemonsqueezy.WebhookRequestSubscription) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.userRepository.LoadBySubscriptionID(ctx, request.Data.ID)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot load user with subscription ID [%s]", request.Data.ID)
	}

	payload := &events.UserSubscriptionCancelledPayload{
		UserID:                  user.ID,
		SubscriptionCancelledAt: request.Data.Attributes.CreatedAt,
		SubscriptionID:          request.Data.ID,
		SubscriptionName:        service.subscriptionName(request.Data.Attributes.VariantName),
		SubscriptionEndsAt:      *request.Data.Attributes.EndsAt,
		SubscriptionStatus:      request.Data.Attributes.Status,
	}

	event, err := service.createEvent(events.UserSubscriptionCancelled, source, payload)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot created [%s] event for user [%s]", events.UserSubscriptionCancelled, payload.UserID)
	}

	if err = service.eventDispatcher.Dispatch(ctx, event); err != nil {
		return stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", events.UserSubscriptionCancelled, payload.UserID)
	}
	ctxLogger.Info(fmt.Sprintf("[%s] subscription [%s] cancelled for user [%s]", payload.SubscriptionName, payload.SubscriptionID, payload.UserID))
	return nil
}

// HandleSubscriptionUpdatedEvent handles the subscription_cancelled lemonsqueezy event
func (service *LemonsqueezyService) HandleSubscriptionUpdatedEvent(ctx context.Context, source string, request *lemonsqueezy.WebhookRequestSubscription) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	if request.Data.Attributes.VariantName == "" && request.Data.Attributes.Status == "active" {
		ctxLogger.Info(fmt.Sprintf("skipping update of subscription [%s] for user [%s] because variant name is empty", request.Data.ID, request.Data.Attributes.UserEmail))
		return nil
	}

	user, err := service.userRepository.LoadBySubscriptionID(ctx, request.Data.ID)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot load user with subscription ID [%s]", request.Data.ID)
	}

	payload := &events.UserSubscriptionUpdatedPayload{
		UserID:                user.ID,
		SubscriptionUpdatedAt: request.Data.Attributes.UpdatedAt,
		SubscriptionID:        request.Data.ID,
		SubscriptionName:      service.subscriptionName(request.Data.Attributes.VariantName),
		SubscriptionEndsAt:    request.Data.Attributes.EndsAt,
		SubscriptionRenewsAt:  request.Data.Attributes.RenewsAt,
		SubscriptionStatus:    request.Data.Attributes.Status,
	}

	event, err := service.createEvent(events.UserSubscriptionUpdated, source, payload)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot created [%s] event for user [%s]", events.UserSubscriptionUpdated, payload.UserID)
	}

	if err = service.eventDispatcher.Dispatch(ctx, event); err != nil {
		return stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", event.Type(), payload.UserID)
	}
	ctxLogger.Info(fmt.Sprintf("[%s] subscription [%s] updated for user [%s]", payload.SubscriptionName, payload.SubscriptionID, payload.UserID))
	return nil
}

// HandleSubscriptionExpiredEvent handles the subscription_expired lemonsqueezy event
func (service *LemonsqueezyService) HandleSubscriptionExpiredEvent(ctx context.Context, source string, request *lemonsqueezy.WebhookRequestSubscription) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.userRepository.LoadBySubscriptionID(ctx, request.Data.ID)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot load user with subscription ID [%s]", request.Data.ID)
	}

	payload := &events.UserSubscriptionExpiredPayload{
		UserID:                user.ID,
		SubscriptionExpiredAt: time.Now().UTC(),
		SubscriptionID:        request.Data.ID,
		IsCancelled:           request.Data.Attributes.Cancelled,
		SubscriptionName:      service.subscriptionName(request.Data.Attributes.VariantName),
		SubscriptionEndsAt:    *request.Data.Attributes.EndsAt,
		SubscriptionStatus:    request.Data.Attributes.Status,
	}

	event, err := service.createEvent(events.UserSubscriptionExpired, source, payload)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot created [%s] event for user [%s]", events.UserSubscriptionExpired, payload.UserID)
	}

	if err = service.eventDispatcher.Dispatch(ctx, event); err != nil {
		return stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", event.Type(), payload.UserID)
	}
	ctxLogger.Info(fmt.Sprintf("[%s] subscription [%s] expired for user [%s]", payload.SubscriptionName, payload.SubscriptionID, payload.UserID))
	return nil
}

// HandleSubscriptionMigratedEvent links a subscription which Lemon Squeezy moved to Stripe.
// Lemon marks its copy as expired, but the customer keeps paying through Stripe.
func (service *LemonsqueezyService) HandleSubscriptionMigratedEvent(ctx context.Context, request *LemonsqueezyMigrationRequest) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	customerID, subscriptionID := request.Meta.Migration.StripeCustomerID, request.Meta.Migration.StripeSubscriptionID
	if customerID == "" || subscriptionID == "" {
		if request.Meta.TestMode || request.Data.Attributes.TestMode {
			ctxLogger.Info(fmt.Sprintf("skipping simulated migration of subscription [%s]", request.Data.ID))
			return nil
		}
		return service.tracer.WrapErrorSpan(span, stacktrace.NewErrorf("missing Stripe IDs for migrated Lemon subscription [%s]", request.Data.ID))
	}

	stripe := service.users.stripe
	if stripe == nil || stripe.checkout == nil || stripe.repo == nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(ErrStripeUnavailable, "cannot link migrated Lemon subscription [%s]", request.Data.ID))
	}

	user, err := service.userRepository.LoadBySubscriptionID(ctx, request.Data.ID)
	if stacktrace.GetCode(err) == repositories.ErrCodeNotFound {
		// Linking replaces the Lemon ID, so a redelivery only matches the customer.
		linked, lookupErr := stripe.repo.UserID(ctx, customerID)
		if lookupErr != nil {
			return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(lookupErr, "cannot look up Stripe customer [%s]", customerID))
		}
		if linked != "" {
			user, err = &entities.User{ID: linked}, nil
		} else {
			// Access can end without linking a customer.
			handled, receiptErr := stripe.repo.Processed(ctx, stripeMigrationReceipt(request.Data.ID, subscriptionID))
			if receiptErr != nil {
				return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(receiptErr, "cannot look up migration of Lemon subscription [%s]", request.Data.ID))
			}
			if handled {
				ctxLogger.Info(fmt.Sprintf("migration of Lemon subscription [%s] was already handled", request.Data.ID))
				return nil
			}
		}
	}
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load user with migrated subscription ID [%s]", request.Data.ID))
	}

	if err = stripe.linkMigratedSubscription(ctx, user.ID, request.Data.ID, customerID, subscriptionID); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot link Lemon subscription [%s] to Stripe subscription [%s]", request.Data.ID, subscriptionID))
	}
	ctxLogger.Info(fmt.Sprintf("Lemon subscription [%s] migrated to Stripe subscription [%s] for user [%s]", request.Data.ID, subscriptionID, user.ID))
	return nil
}

func (service *LemonsqueezyService) subscriptionName(variant string) entities.SubscriptionName {
	if strings.Contains(strings.ToLower(variant), "pro") {
		if strings.Contains(strings.ToLower(variant), "monthly") {
			return entities.SubscriptionNameProMonthly
		}
		return entities.SubscriptionNameProYearly
	}

	if strings.Contains(strings.ToLower(variant), "ultra") {
		if strings.Contains(strings.ToLower(variant), "monthly") {
			return entities.SubscriptionNameUltraMonthly
		}
		return entities.SubscriptionNameUltraYearly
	}

	if strings.Contains(strings.ToLower(variant), "20k") {
		if strings.Contains(strings.ToLower(variant), "monthly") {
			return entities.SubscriptionName20KMonthly
		}
		return entities.SubscriptionName20KYearly
	}

	if strings.Contains(strings.ToLower(variant), "100k") {
		if strings.Contains(strings.ToLower(variant), "monthly") {
			return entities.SubscriptionName100KMonthly
		}
	}

	if strings.Contains(strings.ToLower(variant), "50k") {
		if strings.Contains(strings.ToLower(variant), "monthly") {
			return entities.SubscriptionName50KMonthly
		}
	}

	if strings.Contains(strings.ToLower(variant), "200k") {
		if strings.Contains(strings.ToLower(variant), "monthly") {
			return entities.SubscriptionName200KMonthly
		}
	}

	service.logger.Warn(stacktrace.NewErrorf("unknown subscription variant [%s], defaulting to free", variant))
	return entities.SubscriptionNameFree
}
