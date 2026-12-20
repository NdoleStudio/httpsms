package services

import (
	"context"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/stacktrace"
	"github.com/stripe/stripe-go/v87"
)

// stripeLedger reads and verifies Stripe records without changing local access.
type stripeLedger struct {
	client *stripe.Client
}

func (s *stripeLedger) subscription(ctx context.Context, b *entities.StripeBilling) (*stripe.Subscription, error) {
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

func (s *stripeLedger) paidItem(ctx context.Context, invoice *stripe.Invoice, preferredPrice string) (paidSubscriptionItem, error) {
	if invoice.Status != "paid" {
		return paidSubscriptionItem{}, nil
	}
	lines, err := s.invoiceLines(ctx, invoice)
	if err != nil {
		return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot read Stripe invoice lines")
	}
	paid, err := selectPaidItem(lines, stripeInvoiceSubscription(invoice), preferredPrice)
	if err != nil {
		return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot identify paid invoice item")
	}
	paid.invoiceID = invoice.ID
	return paid, nil
}

func (s *stripeLedger) invoiceLines(ctx context.Context, invoice *stripe.Invoice) ([]*stripe.InvoiceLineItem, error) {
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
		if !stripeLineBelongsToInvoice(line, invoice.ID) {
			return nil, stacktrace.NewErrorf("cannot verify Stripe invoice line")
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func stripeLineBelongsToInvoice(line *stripe.InvoiceLineItem, invoiceID string) bool {
	return line != nil && (line.Invoice == "" || line.Invoice == invoiceID)
}

func stripeInvoicesByStatus(b *entities.StripeBilling, status string) *stripe.InvoiceListParams {
	return &stripe.InvoiceListParams{
		Customer:     stripe.String(b.CustomerID),
		Subscription: stripe.String(b.SubscriptionID),
		Status:       stripe.String(status),
	}
}

// The newest paid tier may be a proration. Only a full recurring line can
// establish the current usage anchor, independently of the selected tier.
func (s *stripeLedger) lastPaidItem(ctx context.Context, b *entities.StripeBilling, knownPrice string) (paidSubscriptionItem, error) {
	var latest paidSubscriptionItem
	params := stripeInvoicesByStatus(b, "paid")
	for invoice, err := range s.client.V1Invoices.List(ctx, params).All(ctx) {
		if err != nil {
			return paidSubscriptionItem{}, stripeFailure(err, "list paid subscription invoices")
		}
		item, err := s.historicalItem(ctx, invoice, b, knownPrice)
		if err != nil {
			return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot read paid invoice history")
		}
		if latest.addPayment(item) {
			break
		}
		if latest.price != "" {
			knownPrice = "" // Older ambiguous tiers cannot override the newest paid one.
		}
	}
	return latest, nil
}

func (s *stripeLedger) historicalItem(ctx context.Context, invoice *stripe.Invoice, b *entities.StripeBilling, knownPrice string) (paidSubscriptionItem, error) {
	if !stripeInvoiceOwned(invoice, b) {
		return paidSubscriptionItem{}, stacktrace.NewErrorf("cannot verify paid subscription history")
	}
	return s.paidItem(ctx, invoice, b.ConfirmedPrice(invoice.ID, knownPrice))
}

// Stopping automatic collection does not prevent manual finalization or payment.
func (s *stripeLedger) settled(ctx context.Context, b *entities.StripeBilling, latest *stripe.Invoice) (bool, error) {
	switch latest.Status {
	case "paid", "void", "uncollectible":
	default:
		return false, nil
	}
	// A draft can become open between reads, never the reverse.
	for _, status := range []string{"draft", "open"} {
		outstanding, err := s.hasInvoice(ctx, b, status)
		if err != nil || outstanding {
			return false, err
		}
	}
	return true, nil
}

func (s *stripeLedger) hasInvoice(ctx context.Context, b *entities.StripeBilling, status string) (bool, error) {
	params := stripeInvoicesByStatus(b, status)
	params.Limit = stripe.Int64(1)
	for invoice, err := range s.client.V1Invoices.List(ctx, params).All(ctx) {
		if err != nil {
			return false, stripeFailure(err, "list outstanding subscription invoices")
		}
		if !stripeInvoiceOwned(invoice, b) {
			return false, stacktrace.NewErrorf("cannot verify outstanding subscription invoices")
		}
		return true, nil
	}
	return false, nil
}
