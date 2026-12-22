package services

import (
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/stripe/stripe-go/v87"
)

type StripeInvoice struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	AmountPaid int64     `json:"amount_paid"`
	Tax        int64     `json:"tax"`
	Currency   string    `json:"currency"`
	PDF        string    `json:"pdf"`
}

type paidSubscriptionItem struct {
	invoiceID       string
	price           string
	end             int64
	anchorDay       int
	anchorInvoiceID string
}

func (paid *paidSubscriptionItem) preserveAnchor(b *entities.StripeBilling) {
	anchorID := b.BillingAnchorInvoiceID
	if anchorID == "" {
		// Older rows only tracked the last paid invoice, possibly a proration.
		anchorID = b.PaidInvoiceID
	}
	if paid.invoiceID != "" && paid.invoiceID == anchorID && b.BillingAnchorDay != 0 {
		paid.anchorDay, paid.anchorInvoiceID = b.BillingAnchorDay, paid.invoiceID
	}
}

func stripeInvoiceSubscription(invoice *stripe.Invoice) string {
	if invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil || invoice.Parent.SubscriptionDetails.Subscription == nil {
		return ""
	}
	return invoice.Parent.SubscriptionDetails.Subscription.ID
}

func stripeInvoiceForCustomer(invoice *stripe.Invoice, customerID string, live bool) bool {
	return invoice != nil && invoice.Livemode == live && invoice.Customer != nil &&
		invoice.Customer.ID == customerID
}

func stripeInvoiceOwned(invoice *stripe.Invoice, b *entities.StripeBilling, live bool) bool {
	return stripeInvoiceForCustomer(invoice, b.CustomerID, live) && stripeInvoiceSubscription(invoice) == b.SubscriptionID
}

func stripeLinePrice(line *stripe.InvoiceLineItem, live bool) string {
	if line == nil || line.Livemode != live || line.Amount <= 0 || line.Quantity != 1 {
		return ""
	}
	if line.Pricing == nil || line.Pricing.PriceDetails == nil {
		return ""
	}
	return stripeInvoicePriceID(line.Pricing.PriceDetails.Price, live)
}

func stripeInvoicePriceID(price *stripe.Price, live bool) string {
	if price == nil {
		return ""
	}
	// Stripe normally sends an unexpanded price ID, which has no livemode flag.
	if price.Object == "" && !price.Livemode {
		return price.ID
	}
	if stripePriceMatchesMode(price, live) {
		return price.ID
	}
	return ""
}

// Stripe can represent subscription prorations using either parent type.
func stripeSubscriptionCharge(parent *stripe.InvoiceLineItemParent, subscription string) bool {
	if parent == nil {
		return true
	}
	if item := parent.SubscriptionItemDetails; item != nil {
		return item.Subscription == subscription
	}
	item := parent.InvoiceItemDetails
	return item != nil && item.Proration && item.Subscription == subscription
}

func recurringStripeLine(line *stripe.InvoiceLineItem) bool {
	return line.Parent != nil && line.Parent.SubscriptionItemDetails != nil &&
		!line.Parent.SubscriptionItemDetails.Proration && line.Period != nil &&
		line.Period.Start > 0 && line.Period.End > line.Period.Start
}

func paidAnchorDay(period *stripe.Period) int {
	start := time.Unix(period.Start, 0).UTC()
	end := time.Unix(period.End, 0).UTC()
	// A full cycle ending on a shorter month's last day can hide its original anchor.
	months := 12*(end.Year()-start.Year()) + int(end.Month()-start.Month())
	if (months == 1 || months == 12) && start.Day() > end.Day() && end.AddDate(0, 0, 1).Day() == 1 {
		return start.Day()
	}
	return end.Day()
}

// A plan change credits the old price and charges the new one, so only the
// charged line identifies the paid plan.
func paidInvoiceItem(invoice *stripe.Invoice, lines []*stripe.InvoiceLineItem) paidSubscriptionItem {
	var paid paidSubscriptionItem
	subscription := stripeInvoiceSubscription(invoice)
	for _, line := range lines {
		price := stripeLinePrice(line, invoice.Livemode)
		if price == "" || !stripeSubscriptionCharge(line.Parent, subscription) {
			continue
		}
		if recurringStripeLine(line) {
			paid.anchorDay, paid.anchorInvoiceID = paidAnchorDay(line.Period), invoice.ID
		}
		if paid.price != "" {
			continue
		}
		paid.invoiceID, paid.price = invoice.ID, price
		if line.Period != nil {
			paid.end = line.Period.End
		}
	}
	return paid
}
