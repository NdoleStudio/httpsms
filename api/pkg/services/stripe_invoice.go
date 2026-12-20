package services

import (
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/stacktrace"
	"github.com/stripe/stripe-go/v87"
)

type paidSubscriptionItem struct {
	price     string
	end       int64
	anchorDay int
}

// Payments arrive newest first. Stop searching once both tier and anchor are known.
func (latest *paidSubscriptionItem) addPayment(item paidSubscriptionItem, knownAnchor int) bool {
	if item.price == "" {
		return false
	}
	if latest.price == "" {
		latest.price, latest.end = item.price, item.end
	}
	latest.anchorDay = item.anchorDay
	return knownAnchor != 0 || latest.anchorDay != 0
}

func stripeInvoiceSubscription(invoice *stripe.Invoice) string {
	if invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil || invoice.Parent.SubscriptionDetails.Subscription == nil {
		return ""
	}
	return invoice.Parent.SubscriptionDetails.Subscription.ID
}

func stripeInvoiceOwned(invoice *stripe.Invoice, b *entities.StripeBilling) bool {
	return invoice != nil && !invoice.Livemode && invoice.Customer != nil &&
		invoice.Customer.ID == b.CustomerID && stripeInvoiceSubscription(invoice) == b.SubscriptionID
}

func stripeLinePrice(line *stripe.InvoiceLineItem) string {
	if line == nil || line.Livemode || line.Amount < 0 || line.Subtotal < 0 || line.Quantity != 1 {
		return ""
	}
	if line.Pricing == nil || line.Pricing.PriceDetails == nil {
		return ""
	}
	price := line.Pricing.PriceDetails.Price
	if !stripeSandboxPrice(price) {
		return ""
	}
	return price.ID
}

// Stripe can represent subscription prorations using either parent type.
func stripeSubscriptionCharge(parent *stripe.InvoiceLineItemParent, subscription string) bool {
	if parent == nil {
		return true
	}
	if item := parent.SubscriptionItemDetails; item != nil {
		return item.Subscription == subscription &&
			(item.ProrationDetails == nil || item.ProrationDetails.CreditedItems == nil)
	}
	item := parent.InvoiceItemDetails
	return item != nil && item.Proration && item.Subscription == subscription &&
		(item.ProrationDetails == nil || item.ProrationDetails.CreditedItems == nil)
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

type invoiceSelection struct {
	paidSubscriptionItem
	charged, ambiguous bool
}

// Only the first charge determines the price. A later full recurring line
// can still establish the usage anchor independently of a proration.
func selectPaidItem(lines []*stripe.InvoiceLineItem, subscription, preferredPrice string) (paidSubscriptionItem, error) {
	var selection invoiceSelection
	for _, line := range lines {
		price := stripeLinePrice(line)
		if price == "" || !stripeSubscriptionCharge(line.Parent, subscription) {
			continue
		}
		if recurringStripeLine(line) {
			selection.anchorDay = paidAnchorDay(line.Period)
		}
		if !selection.charged {
			selection.consider(line, price, preferredPrice)
		}
	}
	return selection.resolve(preferredPrice)
}

func (selection *invoiceSelection) consider(line *stripe.InvoiceLineItem, price, preferredPrice string) {
	selection.charged = line.Amount > 0 || line.Subtotal > 0
	if !selection.charged && selection.price != "" && price != selection.price {
		selection.ambiguous = true
		if price != preferredPrice {
			return
		}
	}
	selection.price, selection.end = price, 0
	if line.Period != nil {
		selection.end = line.Period.End
	}
}

func (selection invoiceSelection) resolve(preferredPrice string) (paidSubscriptionItem, error) {
	if selection.charged || !selection.ambiguous || selection.price == preferredPrice {
		return selection.paidSubscriptionItem, nil
	}
	if preferredPrice == "" {
		return paidSubscriptionItem{}, nil // No confirmed tier yet; check earlier paid invoices.
	}
	return paidSubscriptionItem{}, stacktrace.NewErrorf("cannot distinguish discounted Stripe subscription charges")
}
