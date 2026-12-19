package services

import (
	"context"
	"encoding/json/v2"
	"errors"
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
	Enabled bool `json:"enabled"`
	Portal  bool `json:"portal"`
	Pending bool `json:"pending"`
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
	ErrStripeUnavailable = errors.New("Stripe sandbox is not available for this account")
	ErrStripePending     = errors.New("billing is in progress; check your subscription before retrying")
	ErrStripePlan        = errors.New("select a supported recurring plan")
	ErrStripeEvent       = errors.New("invalid Stripe sandbox event or signature")
)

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
		err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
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
	if err != nil || customer.Livemode || customer.ID == "" || customer.Metadata["user_id"] != user.ID.String() {
		return stacktrace.NewErrorf("could not create sandbox customer")
	}
	b.CustomerID = customer.ID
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
		if err != nil || session.ID == "" || session.Livemode {
			return nil, stacktrace.NewErrorf("could not create sandbox checkout; check price and Managed Payments configuration")
		}
		b.SessionID = session.ID
	}
	// A replayed create response may still say open after the buyer paid.
	session, err := s.client.V1CheckoutSessions.Retrieve(ctx, b.SessionID, nil)
	if err != nil || session.ID != b.SessionID || session.Livemode || session.Customer == nil || session.Customer.ID != b.CustomerID || session.Mode != "subscription" || session.Metadata["user_id"] != user.ID.String() {
		return nil, stacktrace.NewErrorf("cannot verify sandbox checkout ownership")
	}
	return session, nil
}

func (s *StripeService) expire(ctx context.Context, b *entities.StripeBilling) error {
	session, err := s.client.V1CheckoutSessions.Expire(ctx, b.SessionID, nil)
	if err != nil || session.ID != b.SessionID || session.Livemode || session.Status != "expired" {
		return stacktrace.NewErrorf("cannot confirm sandbox checkout expiration; retry later")
	}
	return nil
}

func (s *StripeService) Portal(ctx context.Context, userID entities.UserID) (string, error) {
	if s.client == nil {
		return "", ErrStripeUnavailable
	}
	var result string
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		if !stripeOwner(user, b) || b.CustomerID == "" || b.SubscriptionID == "" {
			return ErrStripeUnavailable
		}
		session, err := s.client.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
			Customer: stripe.String(b.CustomerID), ReturnURL: stripe.String(s.billingURL),
		})
		if err != nil || session.Livemode || session.Customer != b.CustomerID || session.URL == "" {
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
	if s.client == nil {
		return status, nil
	}
	err := s.repo.Update(ctx, userID, "", func(user *entities.User, b *entities.StripeBilling) error {
		if stripeOwner(user, b) {
			// The browser may return before the completion webhook. This read
			// may only report a pending checkout, never change entitlements.
			if b.SessionID != "" && b.SubscriptionID == "" && !b.Pending {
				session, err := s.checkoutSession(ctx, user, b)
				if err != nil {
					return stacktrace.Propagatef(err, "cannot confirm checkout status")
				}
				b.Pending = session.Status == "complete"
			}
			status = StripeStatus{Enabled: true, Portal: b.SubscriptionID != "", Pending: b.Pending}
		}
		return nil
	})
	if err != nil {
		return status, stacktrace.Propagatef(err, "cannot check Stripe availability")
	}
	return status, nil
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
	case "checkout.session.completed", "checkout.session.async_payment_succeeded", "checkout.session.async_payment_failed":
		sessionID = event.GetObjectValue("id")
		subID = event.GetObjectValue("subscription")
	case "invoice.paid", "invoice.payment_failed":
		subID = event.GetObjectValue("parent", "subscription_details", "subscription")
		if subID == "" {
			return nil // One-off invoice.
		}
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		subID = event.GetObjectValue("id")
	default:
		return nil
	}
	customerID := event.GetObjectValue("customer")
	if customerID == "" || (sessionID == "" && subID == "") {
		return ErrStripeEvent
	}
	userID, err := s.repo.UserID(ctx, customerID)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot resolve Stripe event owner")
	}
	err = s.repo.Update(ctx, userID, event.ID, func(user *entities.User, b *entities.StripeBilling) error {
		if b.CustomerID != customerID {
			return stacktrace.NewErrorf("Stripe billing ownership mismatch")
		}
		// Terminated purchases no longer have an associated session. Never
		// adopt a subscription just because its customer or metadata matches.
		if b.SessionID == "" || (sessionID != "" && sessionID != b.SessionID) || (b.SubscriptionID != "" && subID != "" && b.SubscriptionID != subID) {
			return nil
		}
		if !stripeOwner(user, b) {
			return stacktrace.NewErrorf("another provider owns this subscription")
		}
		initial := b.SubscriptionID == ""
		if initial {
			session, err := s.checkoutSession(ctx, user, b)
			if err != nil {
				return stacktrace.Propagatef(err, "cannot reconcile Stripe checkout")
			}
			if session.Status != "complete" || session.Subscription == nil || session.Subscription.ID == "" {
				return ErrStripePending
			}
			if subID != "" && session.Subscription.ID != subID {
				return nil
			}
			b.SubscriptionID = session.Subscription.ID
		}
		sub, err := s.subscription(ctx, b)
		if err != nil {
			return stacktrace.Propagatef(err, "cannot reconcile Stripe subscription")
		}
		if initial && sub.Items.Data[0].Price.ID != s.prices[b.Plan] {
			return stacktrace.NewErrorf("subscription price differs from the checkout selection")
		}
		return s.applySubscription(user, b, sub)
	})
	if err != nil {
		return stacktrace.Propagatef(err, "cannot reconcile Stripe event [%s]", event.ID)
	}
	return nil
}

func (s *StripeService) subscription(ctx context.Context, b *entities.StripeBilling) (*stripe.Subscription, error) {
	params := &stripe.SubscriptionRetrieveParams{}
	params.AddExpand("latest_invoice")
	sub, err := s.client.V1Subscriptions.Retrieve(ctx, b.SubscriptionID, params)
	if err != nil || sub.Livemode || sub.ID != b.SubscriptionID || sub.Customer == nil || sub.Customer.ID != b.CustomerID || sub.Metadata["user_id"] != b.UserID.String() {
		return nil, stacktrace.NewErrorf("cannot verify Stripe subscription ownership")
	}
	if sub.Items == nil || sub.Items.HasMore || len(sub.Items.Data) != 1 || sub.Items.Data[0] == nil || sub.Items.Data[0].Quantity != 1 || sub.Items.Data[0].Price == nil || sub.Items.Data[0].Price.Livemode {
		return nil, stacktrace.NewErrorf("expected a single sandbox subscription price")
	}
	invoice := sub.LatestInvoice
	if invoice == nil || invoice.Livemode || invoice.Customer == nil || invoice.Customer.ID != b.CustomerID || invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil || invoice.Parent.SubscriptionDetails.Subscription == nil || invoice.Parent.SubscriptionDetails.Subscription.ID != sub.ID {
		return nil, stacktrace.NewErrorf("cannot verify latest Stripe subscription invoice")
	}
	return sub, nil
}

// A paid previous invoice is not evidence for an upgrade. Proration invoices
// can include both a credit for the old price and a charge for the new one.
func stripePaid(invoice *stripe.Invoice, price string) bool {
	if invoice.Status != "paid" || invoice.Lines == nil {
		return false
	}
	for _, line := range invoice.Lines.Data {
		if line == nil || line.Amount < 0 || line.Quantity != 1 || line.Pricing == nil || line.Pricing.PriceDetails == nil {
			continue
		}
		if p := line.Pricing.PriceDetails.Price; p != nil && p.ID == price {
			return true
		}
	}
	return false
}

func stripeTerminated(sub *stripe.Subscription) bool {
	return sub.Status == "canceled" || sub.Status == "incomplete_expired"
}

func stripeSettled(invoice *stripe.Invoice) bool {
	return invoice.Status == "paid" || invoice.Status == "void" || invoice.Status == "uncollectible"
}

func (s *StripeService) applySubscription(user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription) error {
	item := sub.Items.Data[0]
	var plan entities.SubscriptionName
	for name, price := range s.prices {
		if price == item.Price.ID {
			plan = name
			break
		}
	}
	if plan == "" {
		return stacktrace.NewErrorf("unknown sandbox price; check STRIPE_PRICE_IDS")
	}
	if stripeTerminated(sub) || sub.Status == "unpaid" {
		user.SubscriptionID, user.SubscriptionName, user.SubscriptionStatus = nil, entities.SubscriptionNameFree, nil
		user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, nil
		b.Pending = stripeTerminated(sub) && !stripeSettled(sub.LatestInvoice)
		if stripeTerminated(sub) && !b.Pending {
			*b = entities.StripeBilling{UserID: user.ID, CustomerID: b.CustomerID}
		}
		return nil
	}
	status := string(sub.Status)
	switch sub.Status {
	case "active", "past_due", "incomplete":
	default:
		return stacktrace.NewErrorf("unsupported sandbox subscription status [%s]", status)
	}
	if sub.Status == "active" && stripePaid(sub.LatestInvoice, item.Price.ID) {
		if item.CurrentPeriodEnd <= 0 {
			return stacktrace.NewErrorf("missing Stripe billing period")
		}
		user.SubscriptionName = plan
		user.SubscriptionID = &sub.ID
		end := time.Unix(item.CurrentPeriodEnd, 0).UTC()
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
			if err != nil || !stripeTerminated(sub) || !stripeSettled(sub.LatestInvoice) {
				return ErrStripePending
			}
			return nil
		}
		session, err := s.checkoutSession(ctx, user, b)
		if err != nil {
			return stacktrace.Propagatef(err, "cannot verify Stripe checkout before deletion")
		}
		switch session.Status {
		case "expired":
			return nil
		case "open":
			return s.expire(ctx, b)
		default:
			return ErrStripePending
		}
	})
}
