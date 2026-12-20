package services

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

type StripeService struct {
	client             *stripe.Client
	repo               *repositories.StripeBillingRepository
	tracer             telemetry.Tracer
	logger             telemetry.Logger
	secret, billingURL string
	prices             map[entities.SubscriptionName]string
}

type StripeStatus struct {
	Enabled  bool `json:"enabled"`
	Portal   bool `json:"portal"`
	Pending  bool `json:"pending"`
	Checkout bool `json:"checkout"`
}

func NewStripeService(logger telemetry.Logger, tracer telemetry.Tracer, repo *repositories.StripeBillingRepository) (*StripeService, error) {
	s := &StripeService{repo: repo, tracer: tracer}
	if os.Getenv("STRIPE_SANDBOX") != "true" {
		return s, nil
	}
	key := os.Getenv("STRIPE_SECRET_KEY")
	s.secret = os.Getenv("STRIPE_WEBHOOK_SECRET")
	if os.Getenv("ENV") != "local" || !stripePrefixed(key, "sk_test_") || !stripePrefixed(s.secret, "whsec_") {
		return nil, stacktrace.NewErrorf("Stripe sandbox requires local mode, a test key and a webhook signing secret")
	}
	var err error
	s.billingURL, err = stripeBillingURL(os.Getenv("STRIPE_WEB_URL"))
	if err != nil {
		return nil, stacktrace.Propagatef(err, "invalid Stripe return URL")
	}
	s.prices, err = stripePricesByPlan(os.Getenv("STRIPE_PRICE_IDS"))
	if err != nil {
		return nil, stacktrace.Propagatef(err, "invalid Stripe price configuration")
	}
	s.logger = logger.WithService("StripeService")
	s.client = stripe.NewClient(key, stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		HTTPClient:    &http.Client{Timeout: 15 * time.Second},
		LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})))
	return s, nil
}

func stripePrefixed(value, prefix string) bool {
	return strings.HasPrefix(value, prefix) && len(value) > len(prefix)
}

func stripeBillingURL(raw string) (string, error) {
	origin, err := url.Parse(raw)
	if err != nil || !stripeWebOrigin(origin) {
		return "", stacktrace.NewErrorf("STRIPE_WEB_URL must be a local origin")
	}
	switch origin.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return origin.Scheme + "://" + origin.Host + "/billing", nil
	default:
		return "", stacktrace.NewErrorf("STRIPE_WEB_URL must use a loopback host")
	}
}

func stripeWebOrigin(origin *url.URL) bool {
	return (origin.Scheme == "http" || origin.Scheme == "https") &&
		origin.User == nil && origin.RawQuery == "" && !origin.ForceQuery &&
		origin.Fragment == "" && (origin.Path == "" || origin.Path == "/")
}

func stripePricesByPlan(raw string) (map[entities.SubscriptionName]string, error) {
	plans := []entities.SubscriptionName{
		entities.SubscriptionName5KMonthly, entities.SubscriptionName5KYearly, entities.SubscriptionName10KMonthly,
		entities.SubscriptionName10KYearly, entities.SubscriptionName20KMonthly, entities.SubscriptionName20KYearly,
		entities.SubscriptionName50KMonthly, entities.SubscriptionName100KMonthly, entities.SubscriptionName200KMonthly,
	}
	var prices map[entities.SubscriptionName]string
	if err := json.Unmarshal([]byte(raw), &prices); err != nil || len(prices) != len(plans) {
		return nil, stacktrace.NewErrorf("STRIPE_PRICE_IDS must map the nine recurring plans")
	}
	for legacy, plan := range stripePlanAliases {
		if price, ok := prices[legacy]; ok {
			prices[plan] = price
			delete(prices, legacy)
		}
	}
	seen := make(map[string]bool)
	for _, plan := range plans {
		price := prices[plan]
		if !stripePrefixed(price, "price_") || seen[price] {
			return nil, stacktrace.NewErrorf("missing or duplicate Stripe price for %s", plan)
		}
		seen[price] = true
	}
	return prices, nil
}

// Accept original price-map keys and in-flight checkouts without creating
// duplicate catalog entries or renaming previously granted subscriptions.
var stripePlanAliases = map[entities.SubscriptionName]entities.SubscriptionName{
	entities.SubscriptionNameProMonthly:   entities.SubscriptionName5KMonthly,
	entities.SubscriptionNameProYearly:    entities.SubscriptionName5KYearly,
	entities.SubscriptionNameUltraMonthly: entities.SubscriptionName10KMonthly,
	entities.SubscriptionNameUltraYearly:  entities.SubscriptionName10KYearly,
}

func stripePlanID(plan entities.SubscriptionName) entities.SubscriptionName {
	if id, ok := stripePlanAliases[plan]; ok {
		return id
	}
	return plan
}

var (
	ErrStripeUnavailable   = errors.New("the Stripe sandbox is not available for this account")
	ErrStripePending       = errors.New("billing is in progress; check your subscription before retrying")
	ErrStripePlan          = errors.New("select a supported recurring plan")
	ErrStripeConfiguration = errors.New("sandbox checkout rejected; verify the configured Stripe price and Managed Payments settings")
	ErrStripeEvent         = errors.New("invalid Stripe sandbox event or signature")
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
	if s.client == nil {
		return "", ErrStripeUnavailable
	}
	plan = stripePlanID(plan)
	if s.prices[plan] == "" {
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
			result, err = s.advanceCheckout(ctx, user, b, plan, reserved)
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

// A rejected or completed session can require a committed state change even
// though the caller must not be redirected to Checkout.
type checkoutStep struct {
	nextAttempt string
	url         string
	afterCommit error
}

func (s *StripeService) advanceCheckout(ctx context.Context, user *entities.User, b *entities.StripeBilling, plan entities.SubscriptionName, reserved string) (checkoutStep, error) {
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
	if errors.Is(err, ErrStripeConfiguration) {
		b.ReleaseAttempt()
		return checkoutStep{afterCommit: ErrStripeConfiguration}, nil
	}
	if err != nil {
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

func (s *StripeService) resumeCheckout(ctx context.Context, b *entities.StripeBilling, plan entities.SubscriptionName, session *stripe.CheckoutSession) (checkoutStep, error) {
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

func (s *StripeService) createCustomer(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	params := &stripe.CustomerCreateParams{Email: stripe.String(user.Email), Metadata: map[string]string{"user_id": user.ID.String()}}
	params.SetIdempotencyKey("customer:" + b.AttemptID)
	customer, err := s.client.V1Customers.Create(ctx, params)
	if err != nil {
		return stripeFailure(err, "create sandbox customer")
	}
	if customer == nil || customer.Livemode || customer.ID == "" || customer.Metadata["user_id"] != user.ID.String() {
		return stacktrace.NewErrorf("could not create sandbox customer")
	}
	b.CustomerID = customer.ID
	b.AttemptAt = time.Now().UTC()
	return nil
}

func (s *StripeService) createCheckoutSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	// Stripe can prune idempotency keys after 24 hours. Never blindly
	// recreate a session whose original outcome can no longer be replayed.
	if time.Since(b.AttemptAt) >= 24*time.Hour {
		return stacktrace.NewErrorf("unconfirmed checkout needs sandbox reconciliation")
	}
	metadata := map[string]string{"user_id": user.ID.String()}
	params := &stripe.CheckoutSessionCreateParams{
		Mode:                stripe.String("subscription"),
		Customer:            stripe.String(b.CustomerID),
		Metadata:            metadata,
		SubscriptionData:    &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: metadata},
		ManagedPayments:     &stripe.CheckoutSessionCreateManagedPaymentsParams{Enabled: stripe.Bool(true)},
		AllowPromotionCodes: stripe.Bool(true),
		LineItems:           []*stripe.CheckoutSessionCreateLineItemParams{{Price: stripe.String(s.prices[stripePlanID(b.Plan)]), Quantity: stripe.Int64(1)}},
		SuccessURL:          stripe.String(s.billingURL + "?stripe=success"),
		CancelURL:           stripe.String(s.billingURL + "?stripe=cancel"),
	}
	params.SetIdempotencyKey("checkout:" + b.AttemptID)
	session, err := s.client.V1CheckoutSessions.Create(ctx, params)
	if stripeCheckoutRejected(err) {
		s.logger.Warn(stripeFailure(err, "create sandbox checkout"))
		return ErrStripeConfiguration
	}
	if err != nil {
		return stripeFailure(err, "create sandbox checkout")
	}
	if session == nil || session.ID == "" || session.Livemode {
		return stacktrace.NewErrorf("could not create sandbox checkout; check price and Managed Payments configuration")
	}
	b.SessionID = session.ID
	return nil
}

func stripeCheckoutRejected(err error) bool {
	var rejection *stripe.Error
	return errors.As(err, &rejection) && rejection.HTTPStatusCode == http.StatusBadRequest &&
		rejection.Type == "invalid_request_error" && rejection.Code != "idempotency_key_in_use" && rejection.Code != "lock_timeout"
}

func (s *StripeService) checkoutSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) (*stripe.CheckoutSession, error) {
	if b.SessionID == "" {
		if err := s.createCheckoutSession(ctx, user, b); err != nil {
			return nil, stacktrace.Propagatef(err, "cannot initialize checkout session")
		}
	}
	// A replayed create response may still say open after the buyer paid.
	params := &stripe.CheckoutSessionRetrieveParams{}
	params.AddExpand("line_items")
	session, err := s.client.V1CheckoutSessions.Retrieve(ctx, b.SessionID, params)
	if err != nil {
		return nil, stripeFailure(err, "retrieve sandbox checkout")
	}
	if !stripeCheckoutOwned(session, user.ID, b) {
		return nil, stacktrace.NewErrorf("cannot verify sandbox checkout ownership")
	}
	return session, nil
}

func stripeCheckoutOwned(session *stripe.CheckoutSession, id entities.UserID, b *entities.StripeBilling) bool {
	return session != nil && session.ID == b.SessionID && !session.Livemode && session.Mode == "subscription" &&
		session.Customer != nil && session.Customer.ID == b.CustomerID && session.Metadata["user_id"] == id.String()
}

func (s *StripeService) expire(ctx context.Context, b *entities.StripeBilling) error {
	params := &stripe.CheckoutSessionExpireParams{}
	params.SetIdempotencyKey("expire:" + b.SessionID)
	session, err := s.client.V1CheckoutSessions.Expire(ctx, b.SessionID, params)
	if err != nil {
		return stripeFailure(err, "expire sandbox checkout")
	}
	if session == nil || session.ID != b.SessionID || session.Livemode || session.Status != "expired" {
		return stacktrace.NewErrorf("cannot confirm sandbox checkout expiration; retry later")
	}
	return nil
}

func (s *StripeService) Portal(ctx context.Context, userID entities.UserID) (string, error) {
	if s.client == nil {
		return "", ErrStripeUnavailable
	}
	var result string
	requestID := uuid.NewString()
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		if !stripeOwner(user, b) || b.CustomerID == "" {
			return ErrStripeUnavailable
		}
		var err error
		result, err = s.createPortalSession(ctx, b.CustomerID, requestID)
		return err
	})
	if err != nil {
		return "", stacktrace.Propagatef(err, "cannot open portal")
	}
	return result, nil
}

func (s *StripeService) createPortalSession(ctx context.Context, customerID, requestID string) (string, error) {
	params := &stripe.BillingPortalSessionCreateParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(s.billingURL + "?stripe=portal"),
	}
	params.SetIdempotencyKey("portal:" + requestID)
	session, err := s.client.V1BillingPortalSessions.Create(ctx, params)
	if err != nil {
		return "", stripeFailure(err, "create sandbox portal session")
	}
	if session == nil || session.Livemode || session.Customer != customerID || session.URL == "" {
		return "", stacktrace.NewErrorf("cannot open sandbox portal; check portal configuration")
	}
	return session.URL, nil
}

func (s *StripeService) Status(ctx context.Context, userID entities.UserID) (StripeStatus, error) {
	var status StripeStatus
	if s.repo == nil {
		return status, nil
	}
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		status = StripeStatus{}
		if !stripeOwner(user, b) {
			return nil
		}
		if err := s.refreshReservation(ctx, user, b); err != nil {
			return stacktrace.Propagatef(err, "cannot confirm checkout status")
		}
		if s.client == nil {
			// Without Stripe we cannot confirm expiration or settlement.
			status.Pending = user.IsOnFreePlan() && b.AttemptID != ""
			return nil
		}
		status = StripeStatus{
			Enabled: true, Portal: b.CustomerID != "", Pending: b.Pending,
			Checkout: stripeCheckoutEligible(user) && stripeCheckoutAvailable(b),
		}
		return nil
	})
	if err != nil {
		return status, stacktrace.Propagatef(err, "cannot check Stripe availability")
	}
	return status, nil
}

// Called under the account lock. Confirm expiration or final settlement
// before releasing a reservation. Only signed events may grant access.
func (s *StripeService) refreshReservation(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	// Checkout cannot be created before the customer binding commits. An
	// in-flight caller rechecks the user and attempt under this same lock.
	if unboundStripeAttempt(b) {
		b.ReleaseAttempt()
		return nil
	}
	if s.client == nil || b.SessionID == "" {
		return nil
	}
	if b.SubscriptionID != "" {
		return s.refreshPendingSubscription(ctx, user, b)
	}
	if b.Pending {
		return nil
	}
	session, err := s.checkoutSession(ctx, user, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot check Stripe reservation")
	}
	switch session.Status {
	case "expired":
		b.ReleaseAttempt()
	case "complete":
		b.Pending = true
	}
	return nil
}

func unboundStripeAttempt(b *entities.StripeBilling) bool {
	return b.AttemptID != "" && b.CustomerID == "" && b.SessionID == "" && b.SubscriptionID == "" && !b.Pending
}

func (s *StripeService) refreshPendingSubscription(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	if !b.Pending || !user.IsOnFreePlan() {
		return nil
	}
	sub, err := s.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot verify pending subscription")
	}
	if stripeTerminated(sub) {
		return s.releaseIfSettled(ctx, b, sub.LatestInvoice)
	}
	return nil
}

func (s *StripeService) Event(ctx context.Context, body []byte, signature string) error {
	if s.client == nil {
		return ErrStripeUnavailable
	}
	ctx, span := s.tracer.Start(ctx)
	defer span.End()
	event, err := webhook.ConstructEvent(body, signature, s.secret)
	if err != nil || !stripeSandboxEvent(event) {
		return ErrStripeEvent
	}
	target, err := stripeEventTarget(event)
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
	err = s.repo.Update(ctx, userID, event.ID, func(user *entities.User, b *entities.StripeBilling) error {
		return s.reconcileEvent(ctx, user, b, target)
	})
	return stacktrace.Propagatef(err, "cannot reconcile Stripe event [%s]", event.ID)
}

func stripeSandboxEvent(event stripe.Event) bool {
	return !event.Livemode && event.ID != "" && event.Data != nil && event.Data.Object["livemode"] != true
}

type stripeTarget struct {
	customerID, sessionID, subscriptionID string
}

// A nil target means the signed event is unrelated to subscription billing.
func stripeEventTarget(event stripe.Event) (*stripeTarget, error) {
	target := &stripeTarget{}
	switch event.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded", "checkout.session.async_payment_failed", "checkout.session.expired":
		return stripeCheckoutTarget(event)
	case "invoice.paid", "invoice.payment_failed", "invoice.updated", "invoice.voided", "invoice.marked_uncollectible":
		var invoice stripe.Invoice
		if err := json.Unmarshal(event.Data.Raw, &invoice); err != nil {
			return nil, ErrStripeEvent
		}
		target.subscriptionID = stripeInvoiceSubscription(&invoice)
		if target.subscriptionID == "" {
			return nil, nil // One-off invoice.
		}
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		target.subscriptionID = event.GetObjectValue("id")
		if target.subscriptionID == "" {
			return nil, ErrStripeEvent
		}
	default:
		return nil, nil
	}
	target.customerID = event.GetObjectValue("customer")
	if target.customerID == "" {
		return nil, ErrStripeEvent
	}
	return target, nil
}

func stripeCheckoutTarget(event stripe.Event) (*stripeTarget, error) {
	target := &stripeTarget{
		sessionID:      event.GetObjectValue("id"),
		customerID:     event.GetObjectValue("customer"),
		subscriptionID: event.GetObjectValue("subscription"),
	}
	if target.sessionID == "" {
		return nil, ErrStripeEvent
	}
	if target.customerID == "" {
		return nil, nil // Guest checkout from another integration.
	}
	return target, nil
}

func (target *stripeTarget) matches(b *entities.StripeBilling) bool {
	if b.AttemptID == "" {
		return false
	}
	if target.sessionID != "" && b.SessionID != "" && target.sessionID != b.SessionID {
		return false
	}
	return target.subscriptionID == "" || b.SubscriptionID == "" || target.subscriptionID == b.SubscriptionID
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
		if err := s.bindCheckout(ctx, user, b, target); err != nil || b.SubscriptionID == "" {
			return err
		}
	}
	sub, err := s.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot reconcile Stripe subscription")
	}
	return s.applySubscription(ctx, user, b, sub)
}

// Bind only the subscription returned by the original checkout, never an ID
// supplied solely by a webhook. Stale or expired sessions stay unbound.
func (s *StripeService) bindCheckout(ctx context.Context, user *entities.User, b *entities.StripeBilling, target *stripeTarget) error {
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
	if err := verifyCheckoutPrice(session.LineItems, s.prices[stripePlanID(b.Plan)]); err != nil {
		return stacktrace.Propagatef(err, "cannot verify original Stripe checkout")
	}
	b.SubscriptionID = session.Subscription.ID
	return nil
}

func completedStripeCheckout(session *stripe.CheckoutSession) bool {
	return session.Status == "complete" && session.Subscription != nil && session.Subscription.ID != ""
}

func stripeSandboxPrice(price *stripe.Price) bool {
	return price != nil && !price.Livemode
}

func verifyCheckoutPrice(lines *stripe.LineItemList, price string) error {
	if lines == nil || lines.HasMore || len(lines.Data) != 1 || lines.Data[0] == nil {
		return stacktrace.NewErrorf("expected a single sandbox checkout line item")
	}
	line := lines.Data[0]
	if line.Quantity != 1 || !stripeSandboxPrice(line.Price) || line.Price.ID == "" || line.Price.ID != price {
		return stacktrace.NewErrorf("completed checkout differs from the selected sandbox plan; disable price upsells")
	}
	return nil
}

func (s *StripeService) subscription(ctx context.Context, b *entities.StripeBilling) (*stripe.Subscription, error) {
	params := &stripe.SubscriptionRetrieveParams{}
	params.AddExpand("latest_invoice")
	sub, err := s.client.V1Subscriptions.Retrieve(ctx, b.SubscriptionID, params)
	if err != nil {
		return nil, stripeFailure(err, "retrieve sandbox subscription")
	}
	if sub == nil || sub.Livemode || sub.ID != b.SubscriptionID || sub.Customer == nil || sub.Customer.ID != b.CustomerID || sub.Metadata["user_id"] != b.UserID.String() {
		return nil, stacktrace.NewErrorf("cannot verify Stripe subscription ownership")
	}
	invoice := sub.LatestInvoice
	if !stripeInvoiceOwned(invoice, b) {
		return nil, stacktrace.NewErrorf("cannot verify latest Stripe subscription invoice")
	}
	return sub, nil
}

func (s *StripeService) paidItem(ctx context.Context, invoice *stripe.Invoice, preferredPrice string) (paidSubscriptionItem, error) {
	if invoice.Status != "paid" {
		return paidSubscriptionItem{}, nil
	}
	lines, err := s.invoiceLines(ctx, invoice)
	if err != nil {
		return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot read Stripe invoice lines")
	}
	return selectPaidItem(lines, stripeInvoiceSubscription(invoice), preferredPrice)
}

func (s *StripeService) invoiceLines(ctx context.Context, invoice *stripe.Invoice) ([]*stripe.InvoiceLineItem, error) {
	if invoice.Lines != nil && !invoice.Lines.HasMore {
		return invoice.Lines.Data, nil
	}
	if invoice.ID == "" {
		return nil, stacktrace.NewErrorf("missing invoice ID for Stripe line lookup")
	}
	var lines []*stripe.InvoiceLineItem
	params := &stripe.InvoiceListLinesParams{Invoice: stripe.String(invoice.ID)}
	for line, err := range s.client.V1Invoices.ListLines(ctx, params).All(ctx) {
		if err != nil {
			return nil, stripeFailure(err, "list paid invoice lines")
		}
		if line == nil || (line.Invoice != "" && line.Invoice != invoice.ID) {
			return nil, stacktrace.NewErrorf("cannot verify Stripe invoice line")
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// The newest paid tier may be a proration. Only a full recurring line can
// establish a missing usage anchor, independently of the selected tier.
func (s *StripeService) lastPaidItem(ctx context.Context, b *entities.StripeBilling, knownPrice string) (paidSubscriptionItem, error) {
	var latest paidSubscriptionItem
	params := &stripe.InvoiceListParams{Customer: stripe.String(b.CustomerID), Subscription: stripe.String(b.SubscriptionID), Status: stripe.String("paid")}
	for invoice, err := range s.client.V1Invoices.List(ctx, params).All(ctx) {
		if err != nil {
			return paidSubscriptionItem{}, stripeFailure(err, "list paid subscription invoices")
		}
		if !stripeInvoiceOwned(invoice, b) {
			return paidSubscriptionItem{}, stacktrace.NewErrorf("cannot verify paid subscription history")
		}
		item, err := s.paidItem(ctx, invoice, knownPrice)
		if err != nil {
			return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot read paid invoice history")
		}
		if latest.addPayment(item, b.BillingAnchorDay) {
			break
		}
		if latest.price != "" {
			knownPrice = "" // Older ambiguous tiers cannot override the newest paid one.
		}
	}
	return latest, nil
}

func stripeTerminated(sub *stripe.Subscription) bool {
	return sub.Status == "canceled" || sub.Status == "incomplete_expired"
}

// Stopping automatic collection does not prevent manual finalization or payment.
func (s *StripeService) settled(ctx context.Context, b *entities.StripeBilling, latest *stripe.Invoice) (bool, error) {
	switch latest.Status {
	case "paid", "void", "uncollectible":
	default:
		return false, nil
	}
	// A draft can become open between reads, never the reverse.
	for _, status := range []string{"draft", "open"} {
		params := &stripe.InvoiceListParams{Customer: stripe.String(b.CustomerID), Subscription: stripe.String(b.SubscriptionID), Status: stripe.String(status)}
		params.Limit = stripe.Int64(1)
		for invoice, err := range s.client.V1Invoices.List(ctx, params).All(ctx) {
			if err != nil {
				return false, stripeFailure(err, "list outstanding subscription invoices")
			}
			if !stripeInvoiceOwned(invoice, b) {
				return false, stacktrace.NewErrorf("cannot verify outstanding subscription invoices")
			}
			return false, nil
		}
	}
	return true, nil
}

func (s *StripeService) plan(price string) entities.SubscriptionName {
	for name, id := range s.prices {
		if id == price {
			return name
		}
	}
	return ""
}

func (s *StripeService) releaseIfSettled(ctx context.Context, b *entities.StripeBilling, invoice *stripe.Invoice) error {
	settled, err := s.settled(ctx, b, invoice)
	b.Pending = !settled
	if err != nil {
		return stacktrace.PropagateWithCodef(err, repositories.ErrCodeStripeSettlementPending, "cannot confirm settlement after termination")
	}
	if settled {
		b.ReleaseAttempt()
	}
	return nil
}

func (s *StripeService) applySubscription(ctx context.Context, user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription) error {
	if stripeTerminated(sub) || sub.Status == "unpaid" {
		return s.revokeSubscription(ctx, user, b, sub)
	}
	item, err := s.subscriptionItem(sub)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot determine Stripe subscription item")
	}
	paid, err := s.confirmedItem(ctx, sub, item, b, user.SubscriptionName)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot determine paid Stripe plan")
	}
	if paid.price != "" {
		if err := s.grantSubscription(user, b, sub, item, paid); err != nil {
			return stacktrace.Propagatef(err, "cannot apply paid subscription")
		}
	}
	b.Pending = user.IsOnFreePlan()
	if !b.Pending {
		updateStripeStatus(user, sub, item.CurrentPeriodEnd)
	}
	return nil
}

func (s *StripeService) revokeSubscription(ctx context.Context, user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription) error {
	user.SubscriptionID, user.SubscriptionName, user.SubscriptionStatus = nil, entities.SubscriptionNameFree, nil
	user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, nil
	b.Pending = false
	if stripeTerminated(sub) {
		return s.releaseIfSettled(ctx, b, sub.LatestInvoice)
	}
	return nil
}

func (s *StripeService) subscriptionItem(sub *stripe.Subscription) (*stripe.SubscriptionItem, error) {
	if sub.Items == nil || sub.Items.HasMore || len(sub.Items.Data) != 1 {
		return nil, stacktrace.NewErrorf("expected a single sandbox subscription price")
	}
	item := sub.Items.Data[0]
	if item == nil || item.Quantity != 1 || !stripeSandboxPrice(item.Price) {
		return nil, stacktrace.NewErrorf("expected a single sandbox subscription price")
	}
	if s.plan(item.Price.ID) == "" {
		return nil, stacktrace.NewErrorf("unknown sandbox price; check STRIPE_PRICE_IDS")
	}
	return item, nil
}

func (s *StripeService) confirmedItem(ctx context.Context, sub *stripe.Subscription, item *stripe.SubscriptionItem, b *entities.StripeBilling, current entities.SubscriptionName) (paidSubscriptionItem, error) {
	switch sub.Status {
	case "incomplete":
		return paidSubscriptionItem{}, nil
	case "active":
		paid, err := s.paidItem(ctx, sub.LatestInvoice, item.Price.ID)
		if err != nil {
			return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot read latest subscription invoice")
		}
		if paid.price == item.Price.ID {
			return paidSubscriptionItem{price: paid.price, end: item.CurrentPeriodEnd}, nil
		}
	case "past_due":
	default:
		return paidSubscriptionItem{}, stacktrace.NewErrorf("unsupported sandbox subscription status [%s]", sub.Status)
	}
	// An active subscription can have an unpaid proration as its latest invoice.
	return s.lastPaidItem(ctx, b, s.prices[stripePlanID(current)])
}

func (s *StripeService) planForSubscription(price string, original entities.SubscriptionName) entities.SubscriptionName {
	plan := s.plan(price)
	// The checkout plan survives payment failures, unlike the user's current allowance.
	if _, legacy := stripePlanAliases[original]; legacy {
		for name, id := range stripePlanAliases {
			if id == plan {
				return name
			}
		}
	}
	return plan
}

func (s *StripeService) grantSubscription(user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription, item *stripe.SubscriptionItem, paid paidSubscriptionItem) error {
	plan := s.planForSubscription(paid.price, b.Plan)
	if plan == "" {
		return stacktrace.NewErrorf("unknown last paid subscription price")
	}
	if paid.end <= 0 {
		paid.end = item.CurrentPeriodEnd
	}
	if paid.end <= 0 {
		return stacktrace.NewErrorf("missing Stripe billing period")
	}
	if b.BillingAnchorDay == 0 {
		b.BillingAnchorDay = paid.anchorDay
	}
	if paid.price == item.Price.ID {
		b.BillingAnchorDay = stripeAnchorDay(sub, b.BillingAnchorDay)
	}
	end := time.Unix(paid.end, 0).UTC()
	user.SubscriptionName = plan
	user.SubscriptionID = &sub.ID
	user.SubscriptionRenewsAt, user.SubscriptionEndsAt = &end, nil
	return nil
}

func stripeAnchorDay(sub *stripe.Subscription, fallback int) int {
	if cfg := sub.BillingCycleAnchorConfig; cfg != nil && cfg.DayOfMonth >= 1 && cfg.DayOfMonth <= 31 {
		return int(cfg.DayOfMonth)
	}
	if sub.BillingCycleAnchor > 0 {
		return time.Unix(sub.BillingCycleAnchor, 0).UTC().Day()
	}
	return fallback
}

func updateStripeStatus(user *entities.User, sub *stripe.Subscription, periodEnd int64) {
	status := string(sub.Status)
	if sub.CancelAtPeriodEnd || sub.CancelAt > 0 {
		status = "cancelled"
		if sub.CancelAt > 0 {
			periodEnd = sub.CancelAt
		}
		end := time.Unix(periodEnd, 0).UTC()
		user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, &end
	}
	user.SubscriptionStatus = &status
}

func (s *StripeService) deleteUser(ctx context.Context, userID entities.UserID) error {
	return s.repo.Delete(ctx, userID, func(user *entities.User, b *entities.StripeBilling) error {
		if !user.IsOnFreePlan() && user.SubscriptionRenewsAt != nil && user.SubscriptionRenewsAt.After(time.Now()) {
			return ErrStripePending
		}
		return s.checkBillingDeletion(ctx, user, b)
	})
}

func (s *StripeService) checkBillingDeletion(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	if b.AttemptID == "" || b.CustomerID == "" {
		if user.SubscriptionID != nil && !hasLemonSubscription(user) {
			return ErrStripePending
		}
		return nil
	}
	if s.client == nil {
		return ErrStripePending
	}
	if b.SubscriptionID != "" {
		return s.checkSubscriptionDeletion(ctx, b)
	}
	return s.closeCheckoutBeforeDeletion(ctx, user, b)
}

func (s *StripeService) checkSubscriptionDeletion(ctx context.Context, b *entities.StripeBilling) error {
	sub, err := s.subscription(ctx, b)
	if err != nil {
		s.logger.Warn(err)
		return ErrStripePending
	}
	if !stripeTerminated(sub) {
		return ErrStripePending
	}
	settled, err := s.settled(ctx, b, sub.LatestInvoice)
	if err != nil {
		s.logger.Warn(err)
		return ErrStripePending
	}
	if !settled {
		return ErrStripePending
	}
	return nil
}

func (s *StripeService) closeCheckoutBeforeDeletion(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	session, err := s.checkoutSession(ctx, user, b)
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
