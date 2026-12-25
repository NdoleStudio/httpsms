package services

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"firebase.google.com/go/auth"
	"github.com/NdoleStudio/httpsms/pkg/emails"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/lemonsqueezy-go"
	plunk "github.com/NdoleStudio/plunk-go"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
)

// UserService is handles user requests
type UserService struct {
	service
	logger             telemetry.Logger
	tracer             telemetry.Tracer
	emailFactory       emails.UserEmailFactory
	mailer             emails.Mailer
	repository         repositories.UserRepository
	dispatcher         *EventDispatcher
	authClient         *auth.Client
	lemonsqueezyClient *lemonsqueezy.Client
	plunkClient        *plunk.Client
	httpClient         *http.Client
	stripe             *StripeService
	mcpUsers           *MCPUserCache
}

// NewUserService creates a new UserService
func NewUserService(
	logger telemetry.Logger,
	tracer telemetry.Tracer,
	repository repositories.UserRepository,
	mailer emails.Mailer,
	emailFactory emails.UserEmailFactory,
	lemonsqueezyClient *lemonsqueezy.Client,
	plunkClient *plunk.Client,
	dispatcher *EventDispatcher,
	authClient *auth.Client,
	httpClient *http.Client,
	stripe *StripeService,
	mcpUsers *MCPUserCache,
) (s *UserService) {
	return &UserService{
		logger:             logger.WithService(fmt.Sprintf("%T", s)),
		tracer:             tracer,
		mailer:             mailer,
		emailFactory:       emailFactory,
		repository:         repository,
		dispatcher:         dispatcher,
		authClient:         authClient,
		lemonsqueezyClient: lemonsqueezyClient,
		plunkClient:        plunkClient,
		httpClient:         httpClient,
		stripe:             stripe,
		mcpUsers:           mcpUsers,
	}
}

// GetSubscriptionPayments fetches the subscription payments for an entities.User
func (service *UserService) GetSubscriptionPayments(ctx context.Context, userID entities.UserID) (invoices []lemonsqueezy.ApiResponseData[lemonsqueezy.SubscriptionInvoiceAttributes, lemonsqueezy.APIResponseRelationshipsSubscriptionInvoice], err error) {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.repository.Load(ctx, userID)
	if err != nil {
		return invoices, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with with ID [%s]", user, userID))
	}

	if !hasLemonSubscription(user) {
		ctxLogger.Info(fmt.Sprintf("no subscription ID found for [%T] with ID [%s], returning empty invoices", user, user.ID))
		return invoices, nil
	}

	ctxLogger.Info(fmt.Sprintf("fetching subscription payments for [%T] with ID [%s] and subscription [%s]", user, user.ID, *user.SubscriptionID))
	invoicesResponse, _, err := service.lemonsqueezyClient.SubscriptionInvoices.List(ctx, map[string]string{"filter[subscription_id]": *user.SubscriptionID})
	if err != nil {
		return invoices, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get invoices for subscription [%s] for [%T] with with ID [%s]", *user.SubscriptionID, user, user.ID))
	}

	ctxLogger.Info(fmt.Sprintf("fetched [%d] payments for [%T] with ID [%s] and subscription ID [%s]", len(invoicesResponse.Data), user, user.ID, *user.SubscriptionID))
	return invoicesResponse.Data, nil
}

// UserInvoiceGenerateParams are parameters for generating a subscription payment invoice
type UserInvoiceGenerateParams struct {
	UserID                entities.UserID
	SubscriptionInvoiceID string
	Name                  string
	Address               string
	City                  string
	State                 string
	Country               string
	ZipCode               string
	Notes                 string
}

// GenerateReceipt generates a receipt for a subscription payment.
func (service *UserService) GenerateReceipt(ctx context.Context, params *UserInvoiceGenerateParams) (io.Reader, error) {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.GetByID(ctx, params.UserID)
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot check billing provider")
	}
	if !hasLemonSubscription(user) || strings.HasPrefix(params.SubscriptionInvoiceID, "in_") {
		return nil, stacktrace.NewErrorf("a Lemon Squeezy subscription and invoice are required")
	}

	payload := map[string]string{
		"name":     params.Name,
		"address":  params.Address,
		"city":     params.City,
		"state":    params.State,
		"country":  params.Country,
		"zip_code": params.ZipCode,
		"notes":    params.Notes,
		"locale":   "en",
	}

	invoice, _, err := service.lemonsqueezyClient.SubscriptionInvoices.Generate(ctx, params.SubscriptionInvoiceID, payload)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not generate subscription payment invoice user with ID [%s] and subscription invoice ID [%s]", params.UserID, params.SubscriptionInvoiceID))
	}

	response, err := service.httpClient.Get(invoice.Meta.Urls.DownloadInvoice)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not download subscription payment invoice for user with ID [%s] and subscription invoice ID [%s]", params.UserID, params.SubscriptionInvoiceID))
	}

	ctxLogger.Info(fmt.Sprintf("generated subscription payment invoice for user with ID [%s] and subscription invoice ID [%s]", params.UserID, params.SubscriptionInvoiceID))
	return response.Body, nil
}

// Get fetches or creates an entities.User
func (service *UserService) Get(ctx context.Context, source string, authUser entities.AuthContext) (*entities.User, error) {
	ctx, span := service.tracer.Start(ctx)
	defer span.End()

	user, isNew, err := service.repository.LoadOrStore(ctx, authUser)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with from [%+#v]", user, authUser))
	}

	if isNew {
		service.dispatchUserCreatedEvent(ctx, source, user)
	}

	return user, nil
}

func (service *UserService) dispatchUserCreatedEvent(ctx context.Context, source string, user *entities.User) {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	event, err := service.createEvent(events.UserAccountCreated, source, &events.UserAccountCreatedPayload{
		UserID:    user.ID,
		Timestamp: time.Now().UTC(),
	})
	if err != nil {
		ctxLogger.Error(stacktrace.Propagatef(err, "cannot create event [%s] for user [%s]", events.UserAccountCreated, user.ID))
		return
	}

	if err = service.dispatcher.Dispatch(ctx, event); err != nil {
		ctxLogger.Error(stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", event.Type(), user.ID))
		return
	}
}

// GetByID fetches an entities.User
func (service *UserService) GetByID(ctx context.Context, userID entities.UserID) (*entities.User, error) {
	ctx, span, _ := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.repository.Load(ctx, userID)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with ID [%s]", user, userID))
	}

	return user, nil
}

// UserUpdateParams are parameters for updating an entities.User
type UserUpdateParams struct {
	Timezone      *time.Location
	ActivePhoneID *uuid.UUID
}

// Update an entities.User
func (service *UserService) Update(ctx context.Context, source string, authUser entities.AuthContext, params UserUpdateParams) (*entities.User, error) {
	ctx, span := service.tracer.Start(ctx)
	defer span.End()

	ctxLogger := service.tracer.CtxLogger(service.logger, span)

	user, isNew, err := service.repository.LoadOrStore(ctx, authUser)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with from [%+#v]", user, authUser))
	}

	if isNew {
		service.dispatchUserCreatedEvent(ctx, source, user)
	}

	err = service.updateProfile(ctx, user, func(u *entities.User) {
		u.Timezone = params.Timezone.String()
		u.ActivePhoneID = params.ActivePhoneID
	})
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot save user with id [%s]", user.ID))
	}

	ctxLogger.Info(fmt.Sprintf("user saved with id [%s] in the userRepository", user.ID))
	return user, nil
}

// UserNotificationUpdateParams are parameters for updating the notifications of a user
type UserNotificationUpdateParams struct {
	MessageStatusEnabled bool
	WebhookEnabled       bool
	HeartbeatEnabled     bool
	NewsletterEnabled    bool
}

// UpdateNotificationSettings for an entities.User
func (service *UserService) UpdateNotificationSettings(ctx context.Context, userID entities.UserID, params *UserNotificationUpdateParams) (*entities.User, error) {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.repository.LoadFresh(ctx, userID)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not load [%T] with ID [%s]", user, userID))
	}

	err = service.updateProfile(ctx, user, func(u *entities.User) {
		u.NotificationWebhookEnabled = params.WebhookEnabled
		u.NotificationHeartbeatEnabled = params.HeartbeatEnabled
		u.NotificationMessageStatusEnabled = params.MessageStatusEnabled
		u.NotificationNewsletterEnabled = params.NewsletterEnabled
	})
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot save user with id [%s] in [%T]", user.ID, service.repository))
	}

	// Retry on every disabled save in case Plunk failed after a previous local update.
	if !user.NotificationNewsletterEnabled && service.plunkClient != nil {
		if _, err = UnsubscribePlunkContact(ctx, service.plunkClient, user.Email); err != nil {
			return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot unsubscribe user [%s] from Plunk", user.ID))
		}
	}

	ctxLogger.Info(fmt.Sprintf("updated notification settings for [%T] with ID [%s] in the [%T]", user, user.ID, service.repository))
	return user, nil
}

// RotateAPIKey for an entities.User
func (service *UserService) RotateAPIKey(ctx context.Context, source string, userID entities.UserID) (*entities.User, error) {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.repository.RotateAPIKey(ctx, userID)
	if err != nil {
		return nil, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not rotate API key for [%T] with ID [%s]", user, userID))
	}

	ctxLogger.Info(fmt.Sprintf("rotated the api key for [%T] with ID [%s] in the [%T]", user, user.ID, service.repository))

	event, err := service.createEvent(events.UserAPIKeyRotated, source, &events.UserAPIKeyRotatedPayload{
		UserID:    user.ID,
		Email:     user.Email,
		Timestamp: time.Now().UTC(),
		Timezone:  user.Timezone,
	})
	if err != nil {
		ctxLogger.Error(stacktrace.Propagatef(err, "cannot create event [%s] for user [%s]", events.UserAPIKeyRotated, user.ID))
		return user, nil
	}

	if err = service.dispatcher.Dispatch(ctx, event); err != nil {
		ctxLogger.Error(stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", event.Type(), user.ID))
		return user, nil
	}

	return user, nil
}

// Delete an entities.User
func (service *UserService) Delete(ctx context.Context, source string, userID entities.UserID) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.repository.LoadFresh(ctx, userID)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load user with ID [%s] from the [%T]", userID, service.repository))
	}

	if !user.IsOnFreePlan() && user.SubscriptionRenewsAt != nil && user.SubscriptionRenewsAt.After(time.Now()) {
		if user.SubscriptionID == nil || hasLemonSubscription(user) {
			return service.tracer.WrapErrorSpan(span, stacktrace.NewErrorf("cannot delete user with ID [%s] because they have an active [%s] subscription which renews at [%s]", userID, user.SubscriptionName, user.SubscriptionRenewsAt))
		}
		// A cancellation can reach Stripe before its webhook updates the local renewal date.
		if !service.tracksStripeBilling() {
			return service.tracer.WrapErrorSpan(span, ErrStripePending)
		}
	}

	if service.tracksStripeBilling() {
		err = service.stripe.deleteUser(ctx, userID)
	} else {
		err = service.repository.Delete(ctx, user)
	}
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not delete user with ID [%s] from the [%T]", userID, service.repository))
	}
	if service.mcpUsers != nil {
		service.mcpUsers.invalidate(userID)
	}

	ctxLogger.Info(fmt.Sprintf("sucessfully deleted user with ID [%s] in the [%T]", userID, service.repository))

	event, err := service.createEvent(events.UserAccountDeleted, source, &events.UserAccountDeletedPayload{
		UserID:    userID,
		UserEmail: user.Email,
		Timestamp: time.Now().UTC(),
	})
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot create event [%s] for user [%s]", events.UserAccountDeleted, userID))
	}

	if err = service.dispatcher.Dispatch(ctx, event); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot dispatch [%s] event for user [%s]", event.Type(), userID))
	}

	return nil
}

// SendAPIKeyRotatedEmail sends an email to an entities.User when the API key is rotated
func (service *UserService) SendAPIKeyRotatedEmail(ctx context.Context, payload *events.UserAPIKeyRotatedPayload) error {
	ctx, span := service.tracer.Start(ctx)
	defer span.End()

	ctxLogger := service.tracer.CtxLogger(service.logger, span)

	email, err := service.emailFactory.APIKeyRotated(payload.Email, payload.Timestamp, payload.Timezone)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot create api key rotated email for user [%s]", payload.UserID))
	}

	if err = service.mailer.Send(ctx, email); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "canot create api key rotated email to user [%s]", payload.UserID))
	}

	ctxLogger.Info(fmt.Sprintf("api key rotated email sent successfully to [%s] with user ID  [%s]", payload.Email, payload.UserID))
	return nil
}

// UserSendPhoneDeadEmailParams are parameters for notifying a user when a phone is dead
type UserSendPhoneDeadEmailParams struct {
	UserID                 entities.UserID
	PhoneID                uuid.UUID
	Owner                  string
	LastHeartbeatTimestamp time.Time
}

// SendPhoneDeadEmail sends an email to an entities.User when a phone is dead
func (service *UserService) SendPhoneDeadEmail(ctx context.Context, params *UserSendPhoneDeadEmailParams) error {
	ctx, span := service.tracer.Start(ctx)
	defer span.End()

	ctxLogger := service.tracer.CtxLogger(service.logger, span)

	user, err := service.repository.Load(ctx, params.UserID)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with ID [%s]", user, params.UserID))
	}

	if !user.NotificationHeartbeatEnabled {
		ctxLogger.Info(fmt.Sprintf("[%s] email notifications disabled for user [%s] with owner [%s]", events.EventTypePhoneHeartbeatOffline, params.UserID, params.Owner))
		return nil
	}

	email, err := service.emailFactory.PhoneDead(user, params.LastHeartbeatTimestamp, params.Owner)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot create phone dead email for user [%s]", params.UserID))
	}

	if err = service.mailer.Send(ctx, email); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "canot send phone dead notification to user [%s]", params.UserID))
	}

	ctxLogger.Info(fmt.Sprintf("phone dead notification sent successfully to [%s] about [%s]", user.Email, params.Owner))
	return nil
}

func hasLemonSubscription(user *entities.User) bool {
	return user.SubscriptionID != nil && !strings.HasPrefix(*user.SubscriptionID, "sub_")
}

func (service *UserService) tracksStripeBilling() bool {
	return service.stripe != nil && service.stripe.repo != nil
}

// The legacy repository saves the whole user. Re-read under the billing lock
// so a concurrent settings change cannot roll back a paid entitlement.
func (service *UserService) updateProfile(ctx context.Context, user *entities.User, update func(*entities.User)) error {
	if service.tracksStripeBilling() {
		return service.stripe.repo.Update(ctx, user.ID, "", func(current *entities.User, _ *entities.StripeBilling) error {
			update(current)
			*user = *current
			return nil
		})
	}
	update(user)
	return service.repository.Update(ctx, user)
}

func (service *UserService) eligibleForLemonUpdate(user *entities.User, subscriptionID string, creating bool) bool {
	if strings.HasPrefix(subscriptionID, "sub_") {
		return false
	}
	if creating {
		return user.SubscriptionID == nil || hasLemonSubscription(user)
	}
	return hasLemonSubscription(user) && *user.SubscriptionID == subscriptionID
}

func (service *UserService) checkLemonCreation(ctx context.Context, user *entities.User, b *entities.StripeBilling, subscriptionID string) error {
	if b.AttemptID != "" {
		if !service.eligibleForLemonUpdate(user, subscriptionID, true) {
			return ErrStripePending
		}
		if err := service.stripe.refreshReservation(ctx, user, b); err != nil {
			return stacktrace.Propagatef(err, "cannot verify checkout before starting Lemon subscription")
		}
		if b.AttemptID != "" {
			return ErrStripePending
		}
	}
	if hasLemonSubscription(user) && *user.SubscriptionID != subscriptionID &&
		(user.SubscriptionStatus == nil || *user.SubscriptionStatus != "cancelled") {
		return stacktrace.NewErrorf("another Lemon subscription is already active for user [%s]", user.ID)
	}
	return nil
}

func (service *UserService) updateLemonWithStripe(ctx context.Context, id entities.UserID, subscriptionID string, creating bool, update func(*entities.User)) error {
	eventID := ""
	if creating {
		eventID = "lemon:created:" + subscriptionID
	}
	return service.stripe.repo.Update(ctx, id, eventID, func(user *entities.User, b *entities.StripeBilling) error {
		if creating {
			if err := service.checkLemonCreation(ctx, user, b, subscriptionID); err != nil {
				return err
			}
		}
		if b.AttemptID == "" && service.eligibleForLemonUpdate(user, subscriptionID, creating) {
			update(user)
		}
		return nil
	})
}

func (service *UserService) updateLemon(ctx context.Context, id entities.UserID, subscriptionID string, creating bool, update func(*entities.User)) error {
	ctx, span := service.tracer.Start(ctx)
	defer span.End()

	if service.tracksStripeBilling() {
		return service.updateLemonWithStripe(ctx, id, subscriptionID, creating, update)
	}

	user, err := service.repository.LoadFresh(ctx, id)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load subscription owner [%s]", id))
	}
	if !service.eligibleForLemonUpdate(user, subscriptionID, creating) {
		return nil
	}
	update(user)
	if err = service.repository.Update(ctx, user); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot update subscription for [%s]", id))
	}
	return nil
}

// StartSubscription starts a subscription for an entities.User
func (service *UserService) StartSubscription(ctx context.Context, params *events.UserSubscriptionCreatedPayload) error {
	return service.updateLemon(ctx, params.UserID, params.SubscriptionID, true, func(user *entities.User) {
		user.SubscriptionID = &params.SubscriptionID
		user.SubscriptionName = params.SubscriptionName
		user.SubscriptionRenewsAt = &params.SubscriptionRenewsAt
		user.SubscriptionStatus = &params.SubscriptionStatus
		user.SubscriptionEndsAt = params.SubscriptionEndsAt
		if params.SubscriptionEndsAt != nil {
			user.SubscriptionRenewsAt = nil
		}
	})
}

// InitiateSubscriptionCancel initiates the cancelling of a subscription on lemonsqueezy
func (service *UserService) InitiateSubscriptionCancel(ctx context.Context, userID entities.UserID) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	user, err := service.repository.LoadFresh(ctx, userID)
	if err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with with ID [%s]", user, userID))
	}

	if !hasLemonSubscription(user) {
		return stacktrace.NewErrorf("no Lemon Squeezy subscription")
	}
	if _, _, err = service.lemonsqueezyClient.Subscriptions.Cancel(ctx, *user.SubscriptionID); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not cancel subscription [%s] for [%T] with with ID [%s]", *user.SubscriptionID, user, user.ID))
	}

	ctxLogger.Info(fmt.Sprintf("cancelled subscription [%s] for user [%s]", *user.SubscriptionID, user.ID))
	return nil
}

// GetSubscriptionUpdateURL fetches the LemonSqueezy page for updating a subscription.
func (service *UserService) GetSubscriptionUpdateURL(ctx context.Context, userID entities.UserID) (url string, err error) {
	ctx, span := service.tracer.Start(ctx)
	defer span.End()

	user, err := service.repository.Load(ctx, userID)
	if err != nil {
		return "", service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get [%T] with with ID [%s]", user, userID))
	}

	if !hasLemonSubscription(user) {
		return "", stacktrace.NewErrorf("no Lemon Squeezy subscription")
	}
	subscription, _, err := service.lemonsqueezyClient.Subscriptions.Get(ctx, *user.SubscriptionID)
	if err != nil {
		return url, service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not get subscription [%s] for [%T] with with ID [%s]", *user.SubscriptionID, user, user.ID))
	}

	return subscription.Data.Attributes.Urls.CustomerPortal, nil
}

// CancelSubscription starts a subscription for an entities.User
func (service *UserService) CancelSubscription(ctx context.Context, params *events.UserSubscriptionCancelledPayload) error {
	return service.updateLemon(ctx, params.UserID, params.SubscriptionID, false, func(user *entities.User) {
		user.SubscriptionName = params.SubscriptionName
		user.SubscriptionRenewsAt = nil
		user.SubscriptionStatus = &params.SubscriptionStatus
		user.SubscriptionEndsAt = &params.SubscriptionEndsAt
	})
}

// ExpireSubscription finishes a subscription for an entities.User
func (service *UserService) ExpireSubscription(ctx context.Context, params *events.UserSubscriptionExpiredPayload) error {
	return service.updateLemon(ctx, params.UserID, params.SubscriptionID, false, func(user *entities.User) {
		user.SubscriptionID = nil
		user.SubscriptionName = entities.SubscriptionNameFree
		user.SubscriptionRenewsAt = nil
		user.SubscriptionStatus = nil
		user.SubscriptionEndsAt = nil
	})
}

// UpdateSubscription updates a subscription for an entities.User
func (service *UserService) UpdateSubscription(ctx context.Context, params *events.UserSubscriptionUpdatedPayload) error {
	if params.SubscriptionStatus != "active" {
		return nil
	}
	return service.updateLemon(ctx, params.UserID, params.SubscriptionID, false, func(user *entities.User) {
		user.SubscriptionName = params.SubscriptionName
		user.SubscriptionEndsAt = params.SubscriptionEndsAt
		user.SubscriptionRenewsAt = &params.SubscriptionRenewsAt
		user.SubscriptionStatus = &params.SubscriptionStatus
	})
}

// DeleteAuthUser deletes an entities.AuthContext from firebase
func (service *UserService) DeleteAuthUser(ctx context.Context, userID entities.UserID) error {
	ctx, span, ctxLogger := service.tracer.StartWithLogger(ctx, service.logger)
	defer span.End()

	if err := service.authClient.DeleteUser(ctx, userID.String()); err != nil {
		return service.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "could not delete [entities.AuthContext] from firebase with ID [%s]", userID))
	}

	ctxLogger.Info(fmt.Sprintf("deleted [entities.AuthContext] from firebase for user with ID [%s]", userID))
	return nil
}
