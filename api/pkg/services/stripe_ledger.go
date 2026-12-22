package services

import (
	"context"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/stacktrace"
	"github.com/stripe/stripe-go/v87"
)

// stripeLedger reads and verifies Stripe records without changing local access.
type stripeLedger struct {
	client *stripe.Client
	live   bool
}

func (s *stripeLedger) invoices(ctx context.Context, customerID string) ([]StripeInvoice, error) {
	// A customer keeps their invoices even after a subscription ends.
	params := &stripe.InvoiceListParams{Customer: stripe.String(customerID), Status: stripe.String("paid")}
	params.Limit = stripe.Int64(10)
	page := s.client.V1Invoices.List(ctx, params)
	if err := page.Err(); err != nil {
		return nil, stripeFailure(err, "list Stripe invoices")
	}
	invoices := make([]StripeInvoice, 0, len(page.Data()))
	for _, invoice := range page.Data() {
		if !stripeInvoiceForCustomer(invoice, customerID, s.live) || invoice.Status != stripe.InvoiceStatusPaid {
			return nil, stacktrace.NewErrorf("cannot verify paid Stripe invoice")
		}
		if stripeInvoiceSubscription(invoice) == "" {
			continue
		}
		var tax int64
		for _, item := range invoice.TotalTaxes {
			if item == nil {
				return nil, stacktrace.NewErrorf("missing Stripe invoice tax")
			}
			tax += item.Amount
		}
		invoices = append(invoices, StripeInvoice{
			ID:         invoice.ID,
			CreatedAt:  time.Unix(invoice.Created, 0).UTC(),
			AmountPaid: invoice.AmountPaid,
			Tax:        tax,
			Currency:   string(invoice.Currency),
			PDF:        invoice.InvoicePDF,
		})
	}
	return invoices, nil
}

func (s *stripeLedger) subscription(ctx context.Context, b *entities.StripeBilling) (*stripe.Subscription, error) {
	params := &stripe.SubscriptionRetrieveParams{}
	params.AddExpand("latest_invoice")
	sub, err := s.client.V1Subscriptions.Retrieve(ctx, b.SubscriptionID, params)
	if err != nil {
		return nil, stripeFailure(err, "retrieve Stripe subscription")
	}
	if sub == nil || sub.Livemode != s.live || sub.ID != b.SubscriptionID || sub.Customer == nil || sub.Customer.ID != b.CustomerID || !stripeSubscriptionOwned(sub, b) {
		return nil, stacktrace.NewErrorf("cannot verify Stripe subscription ownership")
	}
	invoice := sub.LatestInvoice
	if invoice == nil && b.Migrated() {
		return sub, nil // Stripe sends the first invoice at the next renewal.
	}
	if !stripeInvoiceOwned(invoice, b, s.live) {
		return nil, stacktrace.NewErrorf("cannot verify latest Stripe subscription invoice")
	}
	return sub, nil
}

// Lemon Squeezy does not add our metadata to the subscriptions it migrates.
func stripeSubscriptionOwned(sub *stripe.Subscription, b *entities.StripeBilling) bool {
	owner := sub.Metadata["user_id"]
	return owner == b.UserID.String() || (owner == "" && b.Migrated())
}

func (s *stripeLedger) paidItem(ctx context.Context, invoice *stripe.Invoice, preferredPrice string) (paidSubscriptionItem, error) {
	selection, err := s.paidLines(ctx, invoice)
	if err != nil {
		return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot identify paid invoice item")
	}
	paid := selection.resolve(preferredPrice)
	if selection.anchorDay != 0 {
		paid.anchorDay, paid.anchorInvoiceID = selection.anchorDay, selection.invoiceID
	}
	return paid, nil
}

func (s *stripeLedger) paidLines(ctx context.Context, invoice *stripe.Invoice) (invoiceSelection, error) {
	if invoice.Status != "paid" {
		return invoiceSelection{}, nil
	}
	lines, err := s.invoiceLines(ctx, invoice)
	if err != nil {
		return invoiceSelection{}, stacktrace.Propagatef(err, "cannot read Stripe invoice lines")
	}
	return selectInvoiceLines(invoice, lines), nil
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
	history, err := s.paidHistory(ctx, b)
	if err != nil {
		return paidSubscriptionItem{}, err
	}
	return resolvePaidHistory(history, b, knownPrice), nil
}

// paidHistory returns paid invoices, newest first, back to the last full renewal.
func (s *stripeLedger) paidHistory(ctx context.Context, b *entities.StripeBilling) ([]invoiceSelection, error) {
	var history []invoiceSelection
	params := stripeInvoicesByStatus(b, "paid")
	for invoice, err := range s.client.V1Invoices.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, stripeFailure(err, "list paid subscription invoices")
		}
		if !stripeInvoiceOwned(invoice, b, s.live) {
			return nil, stacktrace.NewErrorf("cannot verify paid subscription history")
		}
		selection, err := s.paidLines(ctx, invoice)
		if err != nil {
			return nil, stacktrace.Propagatef(err, "cannot read paid invoice history")
		}
		selection.preserveAnchor(b)
		history = append(history, selection)
		if selection.anchorDay != 0 {
			break
		}
	}
	return history, nil
}

// Stopping automatic collection does not prevent manual finalization or payment.
func (s *stripeLedger) settled(ctx context.Context, b *entities.StripeBilling, latest *stripe.Invoice) (bool, error) {
	if latest != nil {
		switch latest.Status {
		case "paid", "void", "uncollectible":
		default:
			return false, nil
		}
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
		if !stripeInvoiceOwned(invoice, b, s.live) {
			return false, stacktrace.NewErrorf("cannot verify outstanding subscription invoices")
		}
		return true, nil
	}
	return false, nil
}
