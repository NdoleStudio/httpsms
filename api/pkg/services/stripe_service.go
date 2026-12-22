package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v87"
)

// StripeService coordinates account transactions. Stripe-specific operations
// run only after the repository has locked the corresponding user.
type StripeService struct {
	repo          *repositories.StripeBillingRepository
	tracer        telemetry.Tracer
	logger        telemetry.Logger
	secret        string
	live          bool
	checkout      *stripeCheckout
	subscriptions stripeSubscriptions
}

type StripeStatus struct {
	Enabled  bool `json:"enabled"`
	Portal   bool `json:"portal"`
	Pending  bool `json:"pending"`
	Checkout bool `json:"checkout"`
	Invoices bool `json:"invoices,omitempty"`
}

const (
	StripeModeDisabled = "disabled"
	StripeModeSandbox  = "sandbox"
	StripeModeLive     = "live"
)

type StripeConfig struct {
	Environment   string
	Mode          string
	SecretKey     string
	WebhookSecret string
	WebURL        string
	PriceIDs      string
}

func (c StripeConfig) Enabled() bool {
	return (c.Mode == StripeModeSandbox && c.Environment == "local") ||
		(c.Mode == StripeModeLive && c.Environment == "production")
}

func (c StripeConfig) validate() error {
	if !c.Enabled() {
		return stacktrace.NewErrorf("STRIPE_MODE must be disabled, sandbox (ENV=local), or live (ENV=production)")
	}
	mode := "test"
	if c.Mode == StripeModeLive {
		mode = "live"
	}
	if !stripePrefixed(c.SecretKey, "sk_"+mode+"_") && !stripePrefixed(c.SecretKey, "rk_"+mode+"_") {
		return stacktrace.NewErrorf("STRIPE_SECRET_KEY must be a %s secret or restricted key for Stripe %s mode", mode, c.Mode)
	}
	if !stripePrefixed(c.WebhookSecret, "whsec_") {
		return stacktrace.NewErrorf("STRIPE_WEBHOOK_SECRET must be a Stripe webhook signing secret")
	}
	return nil
}

func NewStripeService(logger telemetry.Logger, tracer telemetry.Tracer, repo *repositories.StripeBillingRepository, config StripeConfig) (*StripeService, error) {
	return newStripeService(logger, tracer, repo, config, &stripe.BackendConfig{
		HTTPClient:    &http.Client{Timeout: 15 * time.Second},
		LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})
}

func newStripeService(logger telemetry.Logger, tracer telemetry.Tracer, repo *repositories.StripeBillingRepository, config StripeConfig, backend *stripe.BackendConfig) (*StripeService, error) {
	s := &StripeService{repo: repo, tracer: tracer}
	if config.Mode == "" || config.Mode == StripeModeDisabled {
		return s, nil
	}
	if err := config.validate(); err != nil {
		return nil, stacktrace.Propagatef(err, "invalid Stripe mode or credentials")
	}
	s.live = config.Mode == StripeModeLive
	billingURL, err := stripeBillingURL(config.WebURL, s.live)
	if err != nil {
		return nil, stacktrace.Propagatef(err, "invalid Stripe return URL")
	}
	prices, err := stripePricesByPlan(config.PriceIDs)
	if err != nil {
		return nil, stacktrace.Propagatef(err, "invalid Stripe price configuration")
	}
	s.secret = config.WebhookSecret
	s.logger = logger.WithService("StripeService")
	client := stripe.NewClient(config.SecretKey, stripe.WithBackends(stripe.NewBackendsWithConfig(backend)))
	s.checkout = &stripeCheckout{
		client: client, live: s.live, logger: s.logger, billingURL: billingURL, prices: prices,
		customers: stripeCustomers{client: client, live: s.live},
	}
	s.subscriptions = stripeSubscriptions{ledger: stripeLedger{client: client, live: s.live}, prices: prices}
	return s, nil
}

var (
	ErrStripeUnavailable   = errors.New("this account is not eligible for Stripe billing")
	ErrStripePending       = errors.New("billing is in progress; check your subscription before retrying")
	ErrStripePlan          = errors.New("select a supported recurring plan")
	ErrStripeConfiguration = errors.New("checkout rejected; verify the configured Stripe price and Managed Payments settings")
	ErrStripeEvent         = errors.New("invalid Stripe event, mode or signature")
)

// The SDK's Error() includes full payment objects. Keep the cause for errors.As
// but log only the diagnostic fields needed to locate the request in Stripe.
type stripeRequestError struct {
	cause *stripe.Error
}

func (e stripeRequestError) Error() string {
	return fmt.Sprintf("Stripe status=%d type=%s code=%s param=%s request=%s", e.cause.HTTPStatusCode, e.cause.Type, e.cause.Code, e.cause.Param, e.cause.RequestID)
}

func (e stripeRequestError) Unwrap() error { return e.cause }

func stripeFailure(err error, operation string) error {
	var sdkErr *stripe.Error
	if errors.As(err, &sdkErr) {
		err = stripeRequestError{cause: sdkErr}
	}
	return stacktrace.Propagatef(err, "cannot %s", operation)
}

func stripeOwner(user *entities.User, b *entities.StripeBilling) bool {
	if user.SubscriptionID == nil {
		return user.IsOnFreePlan()
	}
	return *user.SubscriptionID == b.SubscriptionID && strings.HasPrefix(b.SubscriptionID, "sub_")
}

func (s *StripeService) Checkout(ctx context.Context, userID entities.UserID, plan entities.SubscriptionName) (string, error) {
	if s.checkout == nil {
		return "", ErrStripeUnavailable
	}
	plan = stripePlanID(plan)
	if s.checkout.prices[plan] == "" {
		return "", ErrStripePlan
	}
	ctx, span, _ := s.tracer.StartWithLogger(ctx, s.logger)
	defer span.End()
	var reserved string
	// Commit the attempt before contacting Stripe. After a lost response even a
	// different selection must recover the original request before replacing it.
	// At most: reserve, bind customer, replace old choice, obtain open session.
	for range 4 {
		var result checkoutStep
		err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
			var err error
			result, err = s.checkout.advanceCheckout(ctx, user, b, plan, reserved)
			return err
		})
		if err != nil {
			return "", stacktrace.Propagatef(err, "cannot start Stripe checkout")
		}
		if result.nextAttempt == "" {
			return result.url, result.afterCommit
		}
		reserved = result.nextAttempt
	}
	return "", ErrStripePending
}

func (s *StripeService) Invoices(ctx context.Context, userID entities.UserID) ([]StripeInvoice, error) {
	if s.checkout == nil {
		return nil, ErrStripeUnavailable
	}
	ctx, span := s.tracer.Start(ctx)
	defer span.End()
	var customerID string
	err := s.repo.Update(ctx, userID, "", func(_ *entities.User, b *entities.StripeBilling) error {
		if b.CustomerID == "" {
			return ErrStripeUnavailable
		}
		customerID = b.CustomerID
		return nil
	})
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot resolve Stripe invoice owner")
	}
	return s.subscriptions.ledger.invoices(ctx, customerID)
}

func (s *StripeService) Portal(ctx context.Context, userID entities.UserID) (string, error) {
	if s.checkout == nil {
		return "", ErrStripeUnavailable
	}
	var result string
	requestID := uuid.NewString()
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		if !stripeOwner(user, b) || b.CustomerID == "" {
			return ErrStripeUnavailable
		}
		var err error
		result, err = s.checkout.createPortalSession(ctx, b.CustomerID, requestID)
		return err
	})
	if err != nil {
		return "", stacktrace.Propagatef(err, "cannot open portal")
	}
	return result, nil
}

func (s *StripeService) Status(ctx context.Context, userID entities.UserID) (StripeStatus, error) {
	var status StripeStatus
	if s.repo == nil {
		return status, nil
	}
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		var err error
		status, err = s.accountStatus(ctx, user, b)
		// Historical invoices belong to the customer even after switching providers.
		status.Invoices = s.checkout != nil && b.CustomerID != ""
		return err
	})
	if err != nil {
		return status, stacktrace.Propagatef(err, "cannot check Stripe availability")
	}
	return status, nil
}

func (s *StripeService) accountStatus(ctx context.Context, user *entities.User, b *entities.StripeBilling) (StripeStatus, error) {
	if !stripeOwner(user, b) {
		return StripeStatus{}, nil
	}
	if err := s.refreshReservation(ctx, user, b); err != nil {
		return StripeStatus{}, stacktrace.Propagatef(err, "cannot confirm checkout status")
	}
	if s.checkout == nil {
		// Without Stripe we cannot confirm expiration or settlement.
		return StripeStatus{Pending: user.IsOnFreePlan() && b.AttemptID != ""}, nil
	}
	return StripeStatus{
		Enabled:  true,
		Portal:   b.CustomerID != "",
		Pending:  b.Pending,
		Checkout: stripeCheckoutEligible(user) && stripeCheckoutAvailable(b),
	}, nil
}

// Called under the account lock. Confirm expiration or final settlement
// before releasing a reservation. Only signed events may grant access.
func (s *StripeService) refreshReservation(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	if s.checkout == nil || b.AttemptID == "" {
		return nil
	}
	if unboundStripeAttempt(b) {
		// A status read must not discard a customer request's replay key.
		if time.Since(b.AttemptAt) < stripeCheckoutReplayWindow {
			return nil
		}
		return s.checkout.customers.reconcile(ctx, b)
	}
	if b.SubscriptionID != "" {
		return s.subscriptions.refreshPendingSubscription(ctx, user, b)
	}
	if b.Pending {
		return nil
	}
	return s.checkout.refreshSession(ctx, user, b)
}

func unboundStripeAttempt(b *entities.StripeBilling) bool {
	return b.AttemptID != "" && b.CustomerID == "" && b.SessionID == "" && b.SubscriptionID == "" && !b.Pending
}

func (s *StripeService) Event(ctx context.Context, body []byte, signature string) error {
	if s.checkout == nil {
		return ErrStripeUnavailable
	}
	ctx, span := s.tracer.Start(ctx)
	defer span.End()
	target, err := verifiedStripeTarget(body, signature, s.secret, s.live)
	if err != nil || target == nil {
		return err
	}
	userID, err := s.repo.UserID(ctx, target.customerID)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot resolve Stripe event owner")
	}
	if userID == "" {
		return nil
	}
	err = s.repo.Update(ctx, userID, target.eventID, func(user *entities.User, b *entities.StripeBilling) error {
		return s.reconcileEvent(ctx, user, b, target)
	})
	return stacktrace.Propagatef(err, "cannot reconcile Stripe event [%s]", target.eventID)
}

func (s *StripeService) reconcileEvent(ctx context.Context, user *entities.User, b *entities.StripeBilling, target *stripeTarget) error {
	if b.CustomerID != target.customerID {
		return stacktrace.NewErrorf("Stripe billing ownership mismatch")
	}
	if !target.matches(b) {
		return nil
	}
	if !stripeOwner(user, b) {
		return stacktrace.NewErrorf("another provider owns this subscription")
	}
	if b.SubscriptionID == "" {
		if err := s.checkout.bindCheckout(ctx, user, b, target); err != nil || b.SubscriptionID == "" {
			return err
		}
	}
	return s.subscriptions.reconcile(ctx, user, b)
}

// stripeMigrationReceipt identifies a handled migration, even after it ends.
func stripeMigrationReceipt(lemonID, subscriptionID string) string {
	return fmt.Sprintf("lemon_migrated:%s:%s", lemonID, subscriptionID)
}

// linkMigratedSubscription moves an account from its Lemon subscription to the
// Stripe subscription which replaced it, keeping the plan the customer pays for.
func (s *StripeService) linkMigratedSubscription(ctx context.Context, userID entities.UserID, lemonID, customerID, subscriptionID string) error {
	ctx, span, ctxLogger := s.tracer.StartWithLogger(ctx, s.logger)
	defer span.End()
	linked := entities.StripeBilling{
		UserID: userID, CustomerID: customerID, SubscriptionID: subscriptionID, LemonSubscriptionID: lemonID,
		AttemptID: uuid.NewString(), AttemptAt: time.Now().UTC(),
	}
	err := s.repo.Update(ctx, userID, stripeMigrationReceipt(lemonID, subscriptionID), func(user *entities.User, b *entities.StripeBilling) error {
		if user.SubscriptionID == nil || *user.SubscriptionID != lemonID || user.IsOnFreePlan() {
			return stacktrace.NewErrorf("Lemon subscription [%s] no longer pays for user [%s]", lemonID, userID)
		}
		if b.AttemptID != "" {
			return ErrStripePending
		}
		next := linked // The transaction can be retried.
		next.Plan = user.SubscriptionName
		err := s.checkout.customers.verifyMigrated(ctx, &next)
		if errors.Is(err, errStripeCustomerTaken) {
			return s.subscriptions.endMigrated(ctx, user, &next)
		}
		if err != nil {
			return err
		}
		if b.CustomerID != "" && b.CustomerID != customerID {
			ctxLogger.Warn(stacktrace.NewErrorf("replacing Stripe customer [%s] with migrated customer [%s] for user [%s]", b.CustomerID, customerID, userID))
		}
		*b = next
		return s.subscriptions.adoptMigrated(ctx, user, b)
	})
	if err != nil {
		return stacktrace.Propagatef(err, "cannot link migrated Stripe subscription")
	}
	return s.finishMigration(ctx, userID, lemonID, customerID)
}

// finishMigration claims the customer and applies changes made while the link
// was being saved. Their Stripe events had no owner yet and are not resent.
func (s *StripeService) finishMigration(ctx context.Context, userID entities.UserID, lemonID, customerID string) error {
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		if b.CustomerID != customerID {
			return nil
		}
		if err := s.checkout.customers.claim(ctx, b); err != nil {
			return err
		}
		if b.LemonSubscriptionID != lemonID || !stripeOwner(user, b) {
			return nil // It already ended.
		}
		return s.subscriptions.reconcile(ctx, user, b)
	})
	return stacktrace.Propagatef(err, "cannot finish Stripe subscription migration")
}

func (s *StripeService) deleteUser(ctx context.Context, userID entities.UserID) error {
	return s.repo.Delete(ctx, userID, func(user *entities.User, b *entities.StripeBilling) error {
		if !stripeOwner(user, b) && hasDeletionConflict(user) {
			return ErrStripePending
		}
		missingBinding := b.CustomerID == "" || b.AttemptID == ""
		if missingBinding && (b.SubscriptionID != "" || b.SessionID != "" || b.Pending) {
			return ErrStripePending
		}
		return s.deleteStripeCustomer(ctx, user, b)
	})
}

func hasDeletionConflict(user *entities.User) bool {
	if user.SubscriptionID != nil && !hasLemonSubscription(user) {
		return true
	}
	return user.SubscriptionRenewsAt != nil && user.SubscriptionRenewsAt.After(time.Now())
}

func (s *StripeService) deleteStripeCustomer(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	if b.CustomerID == "" && b.AttemptID == "" {
		return nil
	}
	if s.checkout == nil {
		return ErrStripePending
	}
	customer, err := s.checkout.customers.forDeletion(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot verify Stripe customer for account deletion")
	}
	if customer == nil || customer.Deleted {
		return nil
	}
	if err := s.checkBillingDeletion(ctx, user, b); err != nil {
		return err
	}
	if err := s.checkout.customers.checkOtherSubscriptions(ctx, b); err != nil {
		s.logger.Warn(err)
		return ErrStripePending
	}
	// Deleting the customer ends any remaining paid period permanently, even
	// if a portal session is still open. Keep the mapping until Stripe confirms.
	return s.checkout.customers.delete(ctx, customer.ID)
}

func (s *StripeService) checkBillingDeletion(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	if b.AttemptID == "" {
		return nil
	}
	if b.SubscriptionID != "" {
		if err := s.subscriptions.checkDeletion(ctx, b); err != nil {
			s.logger.Warn(err)
			return ErrStripePending
		}
		return nil
	}
	return s.checkout.closeCheckoutBeforeDeletion(ctx, user, b)
}
