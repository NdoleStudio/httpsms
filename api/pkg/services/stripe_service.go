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
	if os.Getenv("ENV") != "local" || !strings.HasPrefix(key, "sk_test_") || len(key) <= 8 || !strings.HasPrefix(s.secret, "whsec_") || len(s.secret) <= 6 {
		return nil, stacktrace.NewErrorf("Stripe sandbox requires local mode, a test key and a webhook signing secret")
	}
	origin, err := url.Parse(os.Getenv("STRIPE_WEB_URL"))
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.User != nil || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") {
		return nil, stacktrace.NewErrorf("STRIPE_WEB_URL must be a local origin")
	}
	switch origin.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		s.billingURL = origin.Scheme + "://" + origin.Host + "/billing"
	default:
		return nil, stacktrace.NewErrorf("STRIPE_WEB_URL must use a loopback host")
	}
	plans := []entities.SubscriptionName{
		entities.SubscriptionNameProMonthly, entities.SubscriptionNameProYearly, entities.SubscriptionNameUltraMonthly,
		entities.SubscriptionNameUltraYearly, entities.SubscriptionName20KMonthly, entities.SubscriptionName20KYearly,
		entities.SubscriptionName50KMonthly, entities.SubscriptionName100KMonthly, entities.SubscriptionName200KMonthly,
	}
	if err := json.Unmarshal([]byte(os.Getenv("STRIPE_PRICE_IDS")), &s.prices); err != nil || len(s.prices) != len(plans) {
		return nil, stacktrace.NewErrorf("STRIPE_PRICE_IDS must map the nine recurring plans")
	}
	seen := make(map[string]bool)
	for _, plan := range plans {
		price := s.prices[plan]
		if !strings.HasPrefix(price, "price_") || len(price) <= 6 || seen[price] {
			return nil, stacktrace.NewErrorf("missing or duplicate Stripe price for %s", plan)
		}
		seen[price] = true
	}
	s.logger = logger.WithService("StripeService")
	s.client = stripe.NewClient(key, stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		HTTPClient:    &http.Client{Timeout: 15 * time.Second},
		LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})))
	return s, nil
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
	if s.prices[plan] == "" {
		return "", ErrStripePlan
	}
	ctx, span, _ := s.tracer.StartWithLogger(ctx, s.logger)
	defer span.End()
	var result, reserved string
	// Commit the attempt before contacting Stripe. After a lost response even a
	// different selection must recover the original request before replacing it.
	// At most: reserve, bind customer, replace old choice, obtain open session.
	for range 4 {
		var outcome error
		previous := reserved
		err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
			result, reserved, outcome = "", previous, nil
			if !user.IsOnFreePlan() || user.SubscriptionID != nil {
				return ErrStripeUnavailable
			}
			if b.SubscriptionID != "" || b.Pending || (reserved != "" && reserved != b.AttemptID) {
				return ErrStripePending
			}
			if b.AttemptID != "" {
				if b.CustomerID == "" {
					reserved = b.AttemptID
					return s.createCustomer(ctx, user, b)
				}
				session, err := s.checkoutSession(ctx, user, b)
				if errors.Is(err, ErrStripeConfiguration) {
					b.ReleaseAttempt()
					outcome = ErrStripeConfiguration
					return nil
				}
				if err != nil {
					return stacktrace.Propagatef(err, "cannot check existing checkout")
				}
				switch session.Status {
				case "open":
					if session.URL == "" {
						return stacktrace.NewErrorf("Stripe returned an open checkout without a URL")
					}
					if b.Plan == plan {
						result = session.URL
						return nil
					}
					if err := s.expire(ctx, b); err != nil {
						return stacktrace.Propagatef(err, "cannot change checkout selection")
					}
				case "expired":
				case "complete":
					// A replay can discover a completed purchase before its ID
					// was saved. Commit the association even though checkout stops.
					b.Pending = true
					outcome = ErrStripePending
					return nil
				default:
					return ErrStripePending
				}
			}
			reserved = uuid.NewString()
			b.Plan, b.AttemptID, b.AttemptAt, b.SessionID = plan, reserved, time.Now().UTC(), ""
			return nil
		})
		if err != nil {
			return "", stacktrace.Propagatef(err, "cannot start Stripe checkout")
		}
		if outcome != nil {
			return "", outcome
		}
		if result != "" {
			return result, nil
		}
	}
	return "", ErrStripePending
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

func (s *StripeService) checkoutSession(ctx context.Context, user *entities.User, b *entities.StripeBilling) (*stripe.CheckoutSession, error) {
	if b.SessionID == "" {
		// Stripe can prune idempotency keys after 24 hours. Never blindly
		// recreate a session whose original outcome can no longer be replayed.
		if time.Since(b.AttemptAt) >= 24*time.Hour {
			return nil, stacktrace.NewErrorf("unconfirmed checkout needs sandbox reconciliation")
		}
		metadata := map[string]string{"user_id": user.ID.String()}
		params := &stripe.CheckoutSessionCreateParams{
			Mode:                stripe.String("subscription"),
			Customer:            stripe.String(b.CustomerID),
			Metadata:            metadata,
			SubscriptionData:    &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: metadata},
			ManagedPayments:     &stripe.CheckoutSessionCreateManagedPaymentsParams{Enabled: stripe.Bool(true)},
			AllowPromotionCodes: stripe.Bool(true),
			LineItems:           []*stripe.CheckoutSessionCreateLineItemParams{{Price: stripe.String(s.prices[b.Plan]), Quantity: stripe.Int64(1)}},
			SuccessURL:          stripe.String(s.billingURL + "?stripe=success"),
			CancelURL:           stripe.String(s.billingURL + "?stripe=cancel"),
		}
		params.SetIdempotencyKey("checkout:" + b.AttemptID)
		session, err := s.client.V1CheckoutSessions.Create(ctx, params)
		var rejection *stripe.Error
		if errors.As(err, &rejection) && rejection.HTTPStatusCode == http.StatusBadRequest && rejection.Type == "invalid_request_error" &&
			rejection.Code != "idempotency_key_in_use" && rejection.Code != "lock_timeout" {
			s.logger.Warn(stripeFailure(err, "create sandbox checkout"))
			return nil, ErrStripeConfiguration
		}
		if err != nil {
			return nil, stripeFailure(err, "create sandbox checkout")
		}
		if session == nil || session.ID == "" || session.Livemode {
			return nil, stacktrace.NewErrorf("could not create sandbox checkout; check price and Managed Payments configuration")
		}
		b.SessionID = session.ID
	}
	// A replayed create response may still say open after the buyer paid.
	params := &stripe.CheckoutSessionRetrieveParams{}
	params.AddExpand("line_items")
	session, err := s.client.V1CheckoutSessions.Retrieve(ctx, b.SessionID, params)
	if err != nil {
		return nil, stripeFailure(err, "retrieve sandbox checkout")
	}
	if session == nil || session.ID != b.SessionID || session.Livemode || session.Customer == nil || session.Customer.ID != b.CustomerID || session.Mode != "subscription" || session.Metadata["user_id"] != user.ID.String() {
		return nil, stacktrace.NewErrorf("cannot verify sandbox checkout ownership")
	}
	return session, nil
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
		result = ""
		if !stripeOwner(user, b) || b.CustomerID == "" {
			return ErrStripeUnavailable
		}
		params := &stripe.BillingPortalSessionCreateParams{
			Customer: stripe.String(b.CustomerID), ReturnURL: stripe.String(s.billingURL + "?stripe=portal"),
		}
		params.SetIdempotencyKey("portal:" + requestID)
		session, err := s.client.V1BillingPortalSessions.Create(ctx, params)
		if err != nil {
			return stripeFailure(err, "create sandbox portal session")
		}
		if session == nil || session.Livemode || session.Customer != b.CustomerID || session.URL == "" {
			return stacktrace.NewErrorf("cannot open sandbox portal; check portal configuration")
		}
		result = session.URL
		return nil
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
		status = StripeStatus{}
		if stripeOwner(user, b) {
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
				Checkout: user.IsOnFreePlan() && user.SubscriptionID == nil && b.SubscriptionID == "" && !b.Pending,
			}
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
	if b.AttemptID != "" && b.CustomerID == "" && b.SessionID == "" && b.SubscriptionID == "" && !b.Pending {
		b.ReleaseAttempt()
		return nil
	}
	if s.client == nil || b.SessionID == "" {
		return nil
	}
	if b.SubscriptionID != "" {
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

func (s *StripeService) Event(ctx context.Context, body []byte, signature string) error {
	if s.client == nil {
		return ErrStripeUnavailable
	}
	ctx, span := s.tracer.Start(ctx)
	defer span.End()
	event, err := webhook.ConstructEvent(body, signature, s.secret)
	if err != nil || event.Livemode || event.ID == "" || event.Data == nil || event.Data.Object["livemode"] == true {
		return ErrStripeEvent
	}
	var sessionID, subID string
	switch event.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded", "checkout.session.async_payment_failed", "checkout.session.expired":
		sessionID = event.GetObjectValue("id")
		subID = event.GetObjectValue("subscription")
		if sessionID == "" {
			return ErrStripeEvent
		}
	case "invoice.paid", "invoice.payment_failed", "invoice.updated", "invoice.voided", "invoice.marked_uncollectible":
		var invoice stripe.Invoice
		if err := json.Unmarshal(event.Data.Raw, &invoice); err != nil {
			return ErrStripeEvent
		}
		subID = stripeInvoiceSubscription(&invoice)
		if subID == "" {
			return nil // One-off invoice.
		}
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		subID = event.GetObjectValue("id")
	default:
		return nil
	}
	customerID := event.GetObjectValue("customer")
	if sessionID != "" && customerID == "" {
		return nil // Guest checkout from another integration.
	}
	if customerID == "" || (sessionID == "" && subID == "") {
		return ErrStripeEvent
	}
	userID, err := s.repo.UserID(ctx, customerID)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot resolve Stripe event owner")
	}
	if userID == "" {
		return nil
	}
	err = s.repo.Update(ctx, userID, event.ID, func(user *entities.User, b *entities.StripeBilling) error {
		if b.CustomerID != customerID {
			return stacktrace.NewErrorf("Stripe billing ownership mismatch")
		}
		// Terminated purchases no longer have an associated session. Never
		// adopt a subscription just because its customer or metadata matches.
		if b.AttemptID == "" || (sessionID != "" && b.SessionID != "" && sessionID != b.SessionID) || (b.SubscriptionID != "" && subID != "" && b.SubscriptionID != subID) {
			return nil
		}
		if !stripeOwner(user, b) {
			return stacktrace.NewErrorf("another provider owns this subscription")
		}
		if b.SubscriptionID == "" {
			// Replay an ambiguous create with the original idempotency key.
			// Never adopt a session ID from a webhook without checking it.
			session, err := s.checkoutSession(ctx, user, b)
			if err != nil {
				return stacktrace.Propagatef(err, "cannot reconcile Stripe checkout")
			}
			if sessionID != "" && session.ID != sessionID {
				return nil
			}
			if session.Status == "expired" {
				b.ReleaseAttempt()
				return nil
			}
			if session.Status != "complete" || session.Subscription == nil || session.Subscription.ID == "" {
				return ErrStripePending
			}
			if subID != "" && session.Subscription.ID != subID {
				return nil
			}
			// The subscription may have changed in the portal before first delivery.
			lines := session.LineItems
			if lines == nil || lines.HasMore || len(lines.Data) != 1 || lines.Data[0] == nil {
				return stacktrace.NewErrorf("expected a single sandbox checkout line item")
			}
			line := lines.Data[0]
			if line.Quantity != 1 || line.Price == nil || line.Price.Livemode || line.Price.ID == "" || line.Price.ID != s.prices[b.Plan] {
				return stacktrace.NewErrorf("completed checkout differs from the selected sandbox plan; disable price upsells")
			}
			b.SubscriptionID = session.Subscription.ID
		}
		sub, err := s.subscription(ctx, b)
		if err != nil {
			return stacktrace.Propagatef(err, "cannot reconcile Stripe subscription")
		}
		return s.applySubscription(ctx, user, b, sub)
	})
	if err != nil {
		return stacktrace.Propagatef(err, "cannot reconcile Stripe event [%s]", event.ID)
	}
	return nil
}

func stripeInvoiceSubscription(invoice *stripe.Invoice) string {
	if invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil || invoice.Parent.SubscriptionDetails.Subscription == nil {
		return ""
	}
	return invoice.Parent.SubscriptionDetails.Subscription.ID
}

func stripeInvoiceOwned(invoice *stripe.Invoice, b *entities.StripeBilling) bool {
	return invoice != nil && !invoice.Livemode && invoice.Customer != nil && invoice.Customer.ID == b.CustomerID && stripeInvoiceSubscription(invoice) == b.SubscriptionID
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

type paidSubscriptionItem struct {
	price     string
	end       int64
	anchorDay int
}

// A paid previous invoice is not evidence for an upgrade. Proration invoices
// can include both a credit for the old price and a charge for the new one.
func (s *StripeService) paidItem(ctx context.Context, invoice *stripe.Invoice, preferredPrice string) (paidSubscriptionItem, error) {
	var paid paidSubscriptionItem
	if invoice.Status != "paid" {
		return paid, nil
	}
	var lines []*stripe.InvoiceLineItem
	if invoice.Lines != nil && !invoice.Lines.HasMore {
		lines = invoice.Lines.Data
	} else {
		if invoice.ID == "" {
			return paid, stacktrace.NewErrorf("missing invoice ID for Stripe line lookup")
		}
		params := &stripe.InvoiceListLinesParams{Invoice: stripe.String(invoice.ID)}
		for line, err := range s.client.V1Invoices.ListLines(ctx, params).All(ctx) {
			if err != nil {
				return paid, stripeFailure(err, "list paid invoice lines")
			}
			if line == nil || (line.Invoice != "" && line.Invoice != invoice.ID) {
				return paid, stacktrace.NewErrorf("cannot verify Stripe invoice line")
			}
			lines = append(lines, line)
		}
	}
	var ambiguous, charged bool
	for _, line := range lines {
		if line == nil || line.Livemode || line.Amount < 0 || line.Subtotal < 0 || line.Quantity != 1 || line.Pricing == nil || line.Pricing.PriceDetails == nil {
			continue
		}
		recurring := false
		if parent := line.Parent; parent != nil {
			subscription := stripeInvoiceSubscription(invoice)
			switch {
			case parent.SubscriptionItemDetails != nil:
				item := parent.SubscriptionItemDetails
				if item.Subscription != subscription || (item.ProrationDetails != nil && item.ProrationDetails.CreditedItems != nil) {
					continue
				}
				recurring = !item.Proration
			case parent.InvoiceItemDetails != nil:
				item := parent.InvoiceItemDetails
				if !item.Proration || item.Subscription != subscription || (item.ProrationDetails != nil && item.ProrationDetails.CreditedItems != nil) {
					continue
				}
			default:
				continue
			}
		}
		p := line.Pricing.PriceDetails.Price
		if p == nil || p.Livemode || p.ID == "" {
			continue
		}
		if recurring && line.Period != nil && line.Period.Start > 0 && line.Period.End > line.Period.Start {
			paid.anchorDay = paidAnchorDay(line.Period)
		}
		if charged {
			continue
		}
		// Classic prorations can omit credit metadata. For historical invoices
		// the tie-breaker is the last confirmed tier, not an unpaid upgrade.
		charge := line.Amount > 0 || line.Subtotal > 0
		if !charge && paid.price != "" && p.ID != paid.price {
			ambiguous = true
			if p.ID != preferredPrice {
				continue
			}
		}
		paid.price, paid.end, charged = p.ID, 0, charge
		if line.Period != nil {
			paid.end = line.Period.End
		}
	}
	if !charged && ambiguous && paid.price != preferredPrice {
		if preferredPrice == "" {
			// On first delivery, keep looking for an earlier proven tier rather
			// than inferring an upgrade from an indistinguishable credit.
			return paidSubscriptionItem{}, nil
		}
		return paidSubscriptionItem{}, stacktrace.NewErrorf("cannot distinguish discounted Stripe subscription charges")
	}
	return paid, nil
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
		if latest.price == "" {
			latest = item
		}
		if latest.price != "" {
			knownPrice = "" // Older ambiguous tiers cannot override the newest paid one.
		}
		if latest.price != "" && (b.BillingAnchorDay != 0 || item.anchorDay != 0) {
			latest.anchorDay = item.anchorDay
			break
		}
	}
	return latest, nil
}

func paidAnchorDay(period *stripe.Period) int {
	start := time.Unix(period.Start, 0).UTC()
	end := time.Unix(period.End, 0).UTC()
	// A full cycle ending on a shorter month's last day can hide the
	// original anchor. A partial proration start is not an anchor.
	months := 12*(end.Year()-start.Year()) + int(end.Month()-start.Month())
	if (months == 1 || months == 12) && start.Day() > end.Day() && end.AddDate(0, 0, 1).Day() == 1 {
		return start.Day()
	}
	return end.Day()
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
		user.SubscriptionID, user.SubscriptionName, user.SubscriptionStatus = nil, entities.SubscriptionNameFree, nil
		user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, nil
		b.Pending = false
		if stripeTerminated(sub) {
			return s.releaseIfSettled(ctx, b, sub.LatestInvoice)
		}
		return nil
	}
	if sub.Items == nil || sub.Items.HasMore || len(sub.Items.Data) != 1 || sub.Items.Data[0] == nil || sub.Items.Data[0].Quantity != 1 || sub.Items.Data[0].Price == nil || sub.Items.Data[0].Price.Livemode {
		return stacktrace.NewErrorf("expected a single sandbox subscription price")
	}
	item := sub.Items.Data[0]
	plan := s.plan(item.Price.ID)
	if plan == "" {
		return stacktrace.NewErrorf("unknown sandbox price; check STRIPE_PRICE_IDS")
	}
	status := string(sub.Status)
	switch sub.Status {
	case "active", "past_due", "incomplete":
	default:
		return stacktrace.NewErrorf("unsupported sandbox subscription status [%s]", status)
	}
	var paidPrice string
	if sub.Status == "active" {
		paid, err := s.paidItem(ctx, sub.LatestInvoice, item.Price.ID)
		if err != nil {
			return stacktrace.Propagatef(err, "cannot read latest subscription invoice")
		}
		paidPrice = paid.price
	}
	periodEnd := item.CurrentPeriodEnd
	if sub.Status == "past_due" || (sub.Status == "active" && paidPrice != item.Price.ID) {
		paid, err := s.lastPaidItem(ctx, b, s.prices[user.SubscriptionName])
		if err != nil {
			return stacktrace.Propagatef(err, "cannot reconcile last paid subscription price")
		}
		if paid.price != "" {
			plan = s.plan(paid.price)
			if plan == "" {
				return stacktrace.NewErrorf("unknown last paid subscription price")
			}
			if paid.end > 0 {
				periodEnd = paid.end
			}
			if b.BillingAnchorDay == 0 {
				b.BillingAnchorDay = paid.anchorDay
			}
		}
		paidPrice = paid.price
	}
	if sub.Status != "incomplete" && paidPrice != "" {
		if periodEnd <= 0 {
			return stacktrace.NewErrorf("missing Stripe billing period")
		}
		user.SubscriptionName = plan
		user.SubscriptionID = &sub.ID
		if paidPrice == item.Price.ID {
			if cfg := sub.BillingCycleAnchorConfig; cfg != nil && cfg.DayOfMonth >= 1 && cfg.DayOfMonth <= 31 {
				b.BillingAnchorDay = int(cfg.DayOfMonth)
			} else if sub.BillingCycleAnchor > 0 {
				b.BillingAnchorDay = time.Unix(sub.BillingCycleAnchor, 0).UTC().Day()
			}
		}
		end := time.Unix(periodEnd, 0).UTC()
		user.SubscriptionRenewsAt, user.SubscriptionEndsAt = &end, nil
	}
	b.Pending = user.IsOnFreePlan()
	if !b.Pending {
		if sub.CancelAtPeriodEnd || sub.CancelAt > 0 {
			status = "cancelled"
			end := time.Unix(item.CurrentPeriodEnd, 0).UTC()
			if sub.CancelAt > 0 {
				end = time.Unix(sub.CancelAt, 0).UTC()
			}
			user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, &end
		}
		user.SubscriptionStatus = &status
	}
	return nil
}

func (s *StripeService) deleteUser(ctx context.Context, userID entities.UserID) error {
	return s.repo.Delete(ctx, userID, func(user *entities.User, b *entities.StripeBilling) error {
		if !user.IsOnFreePlan() && user.SubscriptionRenewsAt != nil && user.SubscriptionRenewsAt.After(time.Now()) {
			return ErrStripePending
		}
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
	})
}
