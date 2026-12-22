package services

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v87"
)

// stripeCheckout owns the lifecycle of hosted Checkout and portal sessions.
type stripeCheckout struct {
	client     *stripe.Client
	live       bool
	logger     telemetry.Logger
	billingURL string
	prices     stripeCatalog
}

// A rejected or completed session can require a committed state change even
// though the caller must not be redirected to Checkout.
type checkoutStep struct {
	nextAttempt string
	url         string
	afterCommit error
}

const stripeCheckoutReplayWindow = 24 * time.Hour

var errStripeCheckoutAbsent = errors.New("no Stripe session found for expired checkout attempt")

func (s *stripeCheckout) advanceCheckout(ctx context.Context, user *entities.User, b *entities.StripeBilling, plan entities.SubscriptionName, reserved string) (checkoutStep, error) {
	if !stripeCheckoutEligible(user) {
		return checkoutStep{}, ErrStripeUnavailable
	}
	if !stripeCheckoutAvailable(b) || (reserved != "" && reserved != b.AttemptID) {
		return checkoutStep{}, ErrStripePending
	}
	if b.AttemptID == "" {
		return reserveCheckout(b, plan), nil
	}
	if b.CustomerID == "" {
		return checkoutStep{nextAttempt: b.AttemptID}, s.createCustomer(ctx, user, b)
	}
	session, err := s.checkoutSession(ctx, user, b)
	switch {
	case errors.Is(err, ErrStripeConfiguration):
		b.ReleaseAttempt()
		return checkoutStep{afterCommit: ErrStripeConfiguration}, nil
	case errors.Is(err, errStripeCheckoutAbsent):
		return reserveCheckout(b, plan), nil
	case err != nil:
		return checkoutStep{}, stacktrace.Propagatef(err, "cannot check existing checkout")
	}
	return s.resumeCheckout(ctx, b, plan, session)
}

func stripeCheckoutEligible(user *entities.User) bool {
	return user.IsOnFreePlan() && user.SubscriptionID == nil
}

func stripeCheckoutAvailable(b *entities.StripeBilling) bool {
	return b.SubscriptionID == "" && !b.Pending
}

func reserveCheckout(b *entities.StripeBilling, plan entities.SubscriptionName) checkoutStep {
	b.Plan, b.AttemptID, b.AttemptAt, b.SessionID = plan, uuid.NewString(), time.Now().UTC(), ""
	return checkoutStep{nextAttempt: b.AttemptID}
}

func (s *stripeCheckout) resumeCheckout(ctx context.Context, b *entities.StripeBilling, plan entities.SubscriptionName, session *stripe.CheckoutSession) (checkoutStep, error) {
	switch session.Status {
	case "open":
		if session.URL == "" {
			return checkoutStep{}, stacktrace.NewErrorf("Stripe returned an open checkout without a URL")
		}
		if stripePlanID(b.Plan) == plan {
			return checkoutStep{url: session.URL}, nil
		}
		if err := s.expire(ctx, b); err != nil {
			return checkoutStep{}, stacktrace.Propagatef(err, "cannot change checkout selection")
		}
	case "expired":
	case "complete":
		b.Pending = true
		return checkoutStep{afterCommit: ErrStripePending}, nil
	default:
		return checkoutStep{}, ErrStripePending
	}
	return reserveCheckout(b, plan), nil
}

func (s *stripeCheckout) createCustomer(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	params := &stripe.CustomerCreateParams{Email: stripe.String(user.Email), Metadata: map[string]string{"user_id": user.ID.String()}}
	params.SetIdempotencyKey("customer:" + b.AttemptID)
	customer, err := s.client.V1Customers.Create(ctx, params)
	if err != nil {
		return stripeFailure(err, "create Stripe customer")
	}
	if !s.ownsCustomer(customer, user.ID) {
		return stacktrace.NewErrorf("could not verify Stripe customer")
	}
	b.CustomerID = customer.ID
	b.AttemptAt = time.Now().UTC()
	return nil
}

func (s *stripeCheckout) ownsCustomer(customer *stripe.Customer, userID entities.UserID) bool {
	return customer != nil && !customer.Deleted && customer.ID != "" &&
		customer.Livemode == s.live && customer.Metadata["user_id"] == userID.String()
}

func (s *stripeCheckout) customerForDeletion(ctx context.Context, b *entities.StripeBilling) (*stripe.Customer, error) {
	customer, err := s.client.V1Customers.Retrieve(ctx, b.CustomerID, nil)
	if err != nil {
		return nil, stripeFailure(err, "retrieve Stripe customer before deletion")
	}
	if customer == nil || customer.ID != b.CustomerID {
		return nil, stacktrace.NewErrorf("unexpected Stripe customer before deletion")
	}
	// Stripe returns only the ID and deleted flag if a previous attempt succeeded.
	if !customer.Deleted && !s.ownsCustomer(customer, b.UserID) {
		return nil, stacktrace.NewErrorf("cannot verify Stripe customer ownership before deletion")
	}
	return customer, nil
}

func (s *stripeCheckout) deleteCustomer(ctx context.Context, customerID string) error {
	customer, err := s.client.V1Customers.Delete(ctx, customerID, nil)
	if err != nil {
		return stripeFailure(err, "delete Stripe customer")
	}
	if customer == nil || customer.ID != customerID || !customer.Deleted {
		return stacktrace.NewErrorf("Stripe did not confirm customer deletion")
	}
	return nil
}

func (s *stripeCheckout) createCheckoutSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	metadata := map[string]string{"user_id": user.ID.String()}
	params := &stripe.CheckoutSessionCreateParams{
		Mode:                stripe.String("subscription"),
		Customer:            stripe.String(b.CustomerID),
		ClientReferenceID:   stripe.String(b.AttemptID),
		Metadata:            metadata,
		SubscriptionData:    &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: metadata},
		ManagedPayments:     &stripe.CheckoutSessionCreateManagedPaymentsParams{Enabled: stripe.Bool(true)},
		AllowPromotionCodes: stripe.Bool(true),
		LineItems:           []*stripe.CheckoutSessionCreateLineItemParams{{Price: stripe.String(s.prices.price(b.Plan)), Quantity: stripe.Int64(1)}},
		SuccessURL:          stripe.String(s.billingURL + "?stripe=success"),
		CancelURL:           stripe.String(s.billingURL + "?stripe=cancel"),
	}
	params.SetIdempotencyKey("checkout:" + b.AttemptID)
	session, err := s.client.V1CheckoutSessions.Create(ctx, params)
	if stripeCheckoutRejected(err) {
		s.logger.Warn(stripeFailure(err, "create Stripe checkout"))
		return ErrStripeConfiguration
	}
	if err != nil {
		return stripeFailure(err, "create Stripe checkout")
	}
	if session == nil || session.ID == "" || session.Livemode != s.live {
		return stacktrace.NewErrorf("could not create Stripe checkout; check price and Managed Payments configuration")
	}
	b.SessionID = session.ID
	return nil
}

func stripeCheckoutRejected(err error) bool {
	var rejection *stripe.Error
	return errors.As(err, &rejection) && rejection.HTTPStatusCode == http.StatusBadRequest &&
		rejection.Type == "invalid_request_error" && rejection.Code != "idempotency_key_in_use" && rejection.Code != "lock_timeout"
}

func (s *stripeCheckout) checkoutSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) (*stripe.CheckoutSession, error) {
	// Replaying a pruned idempotency key could create a second subscription.
	var createErr error
	if b.SessionID == "" && time.Since(b.AttemptAt) < stripeCheckoutReplayWindow {
		createErr = s.createCheckoutSession(ctx, user, b)
		if errors.Is(createErr, ErrStripeConfiguration) {
			return nil, createErr
		}
	}
	// Stripe can cache a 500 even when the session was created.
	session, err := s.existingSession(ctx, user, b)
	if createErr != nil && (errors.Is(err, ErrStripePending) || errors.Is(err, errStripeCheckoutAbsent)) {
		return nil, stacktrace.Propagatef(createErr, "cannot initialize checkout session")
	}
	return session, err
}

func (s *stripeCheckout) recoverSession(ctx context.Context, b *entities.StripeBilling) error {
	if b.CustomerID == "" || b.AttemptID == "" {
		return ErrStripePending
	}
	id, err := s.findSessionID(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot recover Stripe checkout")
	}
	if id == "" {
		if time.Since(b.AttemptAt) >= stripeCheckoutReplayWindow {
			return errStripeCheckoutAbsent
		}
		return ErrStripePending
	}
	b.SessionID = id
	return nil
}

func (s *stripeCheckout) findSessionID(ctx context.Context, b *entities.StripeBilling) (string, error) {
	params := &stripe.CheckoutSessionListParams{Customer: stripe.String(b.CustomerID)}
	params.Limit = stripe.Int64(100)
	var match string
	for session, err := range s.client.V1CheckoutSessions.List(ctx, params).All(ctx) {
		if err != nil {
			return "", stripeFailure(err, "list Stripe checkout sessions")
		}
		if !s.validSessionCandidate(session, b) {
			return "", stacktrace.NewErrorf("cannot verify Stripe checkout session list")
		}
		if session.ClientReferenceID != b.AttemptID {
			continue
		}
		if match != "" || !stripeSessionOwner(session, b.UserID) {
			return "", stacktrace.NewErrorf("cannot uniquely identify Stripe checkout attempt")
		}
		match = session.ID
	}
	return match, nil
}

func (s *stripeCheckout) validSessionCandidate(session *stripe.CheckoutSession, b *entities.StripeBilling) bool {
	if session == nil || session.ID == "" || session.Livemode != s.live || session.Customer == nil || session.Customer.ID != b.CustomerID {
		return false
	}
	// Pre-rollout sessions have no attempt reference. Never treat a possible
	// open or paid checkout from that period as proof that no session exists.
	return session.ClientReferenceID != "" || session.Status == "expired" ||
		(session.Created > 0 && session.Created < b.AttemptAt.Unix())
}

func stripeSessionOwner(session *stripe.CheckoutSession, id entities.UserID) bool {
	return session.Mode == "subscription" && session.Metadata["user_id"] == id.String()
}

func (s *stripeCheckout) existingSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) (*stripe.CheckoutSession, error) {
	if b.SessionID == "" {
		if err := s.recoverSession(ctx, b); err != nil {
			return nil, err
		}
	}
	// A replayed create response may still say open after the buyer paid.
	params := &stripe.CheckoutSessionRetrieveParams{}
	params.AddExpand("line_items")
	session, err := s.client.V1CheckoutSessions.Retrieve(ctx, b.SessionID, params)
	if err != nil {
		return nil, stripeFailure(err, "retrieve Stripe checkout")
	}
	if !s.ownsSession(session, user.ID, b) {
		return nil, stacktrace.NewErrorf("cannot verify Stripe checkout ownership")
	}
	return session, nil
}

func (s *stripeCheckout) ownsSession(session *stripe.CheckoutSession, id entities.UserID, b *entities.StripeBilling) bool {
	return session != nil && session.ID == b.SessionID && session.Livemode == s.live && stripeSessionOwner(session, id) &&
		(session.ClientReferenceID == "" || session.ClientReferenceID == b.AttemptID) &&
		session.Customer != nil && session.Customer.ID == b.CustomerID
}

func (s *stripeCheckout) refreshSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	session, err := s.existingSession(ctx, user, b)
	switch {
	case errors.Is(err, ErrStripePending):
		return nil // Keep the original key available for a retry.
	case errors.Is(err, errStripeCheckoutAbsent):
		b.ReleaseAttempt()
	case err != nil:
		return stacktrace.Propagatef(err, "cannot check Stripe reservation")
	case session.Status == "expired":
		b.ReleaseAttempt()
	case session.Status == "complete":
		b.Pending = true
	}
	return nil
}

func (s *stripeCheckout) expire(ctx context.Context, b *entities.StripeBilling) error {
	params := &stripe.CheckoutSessionExpireParams{}
	params.SetIdempotencyKey("expire:" + b.SessionID)
	session, err := s.client.V1CheckoutSessions.Expire(ctx, b.SessionID, params)
	if err != nil {
		return stripeFailure(err, "expire Stripe checkout")
	}
	if session == nil || session.ID != b.SessionID || session.Livemode != s.live || session.Status != "expired" {
		return stacktrace.NewErrorf("cannot confirm Stripe checkout expiration; retry later")
	}
	return nil
}

func (s *stripeCheckout) createPortalSession(ctx context.Context, customerID, requestID string) (string, error) {
	params := &stripe.BillingPortalSessionCreateParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(s.billingURL + "?stripe=portal"),
	}
	params.SetIdempotencyKey("portal:" + requestID)
	session, err := s.client.V1BillingPortalSessions.Create(ctx, params)
	if err != nil {
		return "", stripeFailure(err, "create Stripe portal session")
	}
	if session == nil || session.Livemode != s.live || session.Customer != customerID || session.URL == "" {
		return "", stacktrace.NewErrorf("cannot open Stripe portal; check portal configuration")
	}
	return session.URL, nil
}

// Bind only the subscription returned by the original checkout, never an ID
// supplied solely by a webhook. Stale or expired sessions stay unbound.
func (s *stripeCheckout) bindCheckout(ctx context.Context, user *entities.User, b *entities.StripeBilling, target *stripeTarget) error {
	session, err := s.checkoutSession(ctx, user, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot reconcile Stripe checkout")
	}
	if target.sessionID != "" && session.ID != target.sessionID {
		return nil
	}
	if session.Status == "expired" {
		b.ReleaseAttempt()
		return nil
	}
	if !completedStripeCheckout(session) {
		return ErrStripePending
	}
	if target.subscriptionID != "" && session.Subscription.ID != target.subscriptionID {
		return nil
	}
	if err := s.verifyCheckoutPrice(session.LineItems, s.prices.price(b.Plan)); err != nil {
		return stacktrace.Propagatef(err, "cannot verify original Stripe checkout")
	}
	b.SubscriptionID = session.Subscription.ID
	return nil
}

func completedStripeCheckout(session *stripe.CheckoutSession) bool {
	return session.Status == "complete" && session.Subscription != nil && session.Subscription.ID != ""
}

func (s *stripeCheckout) verifyCheckoutPrice(lines *stripe.LineItemList, price string) error {
	if lines == nil || lines.HasMore || len(lines.Data) != 1 || lines.Data[0] == nil {
		return stacktrace.NewErrorf("expected a single Stripe checkout line item")
	}
	line := lines.Data[0]
	if line.Quantity != 1 || !stripePriceMatchesMode(line.Price, s.live) || line.Price.ID != price {
		return stacktrace.NewErrorf("completed checkout differs from the selected Stripe plan; disable price upsells")
	}
	return nil
}

func (s *stripeCheckout) closeCheckoutBeforeDeletion(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	session, err := s.existingSession(ctx, user, b)
	if errors.Is(err, errStripeCheckoutAbsent) {
		return nil
	}
	if err != nil {
		s.logger.Warn(stacktrace.Propagatef(err, "cannot verify Stripe checkout before deletion"))
		return ErrStripePending
	}
	switch session.Status {
	case "expired":
		return nil
	case "open":
		if err := s.expire(ctx, b); err != nil {
			s.logger.Warn(err)
			return ErrStripePending
		}
		return nil
	default:
		return ErrStripePending
	}
}
