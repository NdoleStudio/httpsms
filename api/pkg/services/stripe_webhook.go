package services

import (
	"encoding/json/v2"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

func verifiedStripeTarget(body []byte, signature, secret string, live bool) (*stripeTarget, error) {
	event, err := webhook.ConstructEvent(body, signature, secret)
	if err != nil || !stripeEventMatchesMode(event, live) {
		return nil, ErrStripeEvent
	}
	return stripeEventTarget(event)
}

func stripeEventMatchesMode(event stripe.Event, live bool) bool {
	if event.Livemode != live || event.ID == "" || event.Data == nil {
		return false
	}
	objectMode, present := event.Data.Object["livemode"]
	return !present || objectMode == live
}

type stripeTarget struct {
	eventID, customerID, sessionID, subscriptionID string
}

// A nil target means the signed event is unrelated to subscription billing.
func stripeEventTarget(event stripe.Event) (*stripeTarget, error) {
	target := &stripeTarget{eventID: event.ID}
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
		eventID:        event.ID,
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
