package services

import (
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/stripe/stripe-go/v87"
)

type paidSubscriptionItem struct {
	invoiceID string
	price     string
	end       int64
	anchorDay int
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
	invoiceID  string
	anchorDay  int
	charge     paidSubscriptionItem
	discounts  []paidSubscriptionItem
	prorations int
}

func selectInvoiceLines(invoice *stripe.Invoice, lines []*stripe.InvoiceLineItem) invoiceSelection {
	selection := invoiceSelection{invoiceID: invoice.ID}
	subscription := stripeInvoiceSubscription(invoice)
	for _, line := range lines {
		price := stripeLinePrice(line)
		if price == "" || !stripeSubscriptionCharge(line.Parent, subscription) {
			continue
		}
		if recurringStripeLine(line) {
			selection.anchorDay = paidAnchorDay(line.Period)
		}
		if selection.charge.price == "" {
			selection.consider(line, price)
		}
	}
	return selection
}

func (selection *invoiceSelection) consider(line *stripe.InvoiceLineItem, price string) {
	item := paidSubscriptionItem{invoiceID: selection.invoiceID, price: price}
	if line.Period != nil {
		item.end = line.Period.End
	}
	if line.Amount > 0 || line.Subtotal > 0 {
		selection.charge = item
		return
	}
	selection.discounts = append(selection.discounts, item)
	if isStripeProration(line.Parent) {
		selection.prorations++
	}
}

func isStripeProration(parent *stripe.InvoiceLineItemParent) bool {
	if parent == nil {
		return false
	}
	if item := parent.SubscriptionItemDetails; item != nil {
		return item.Proration
	}
	return parent.InvoiceItemDetails != nil && parent.InvoiceItemDetails.Proration
}

func (selection invoiceSelection) resolve(preferred string) paidSubscriptionItem {
	if selection.charge.price != "" {
		return selection.charge
	}
	if len(selection.discounts) == 0 {
		return paidSubscriptionItem{}
	}
	candidate := selection.discounts[0]
	for _, item := range selection.discounts {
		if item.price == preferred {
			return item
		}
		if candidate.price != item.price {
			candidate = paidSubscriptionItem{}
		}
	}
	return candidate
}

// Stripe lists invoices newest first. Replay paid changes from the last
// recurring charge so each credit can be matched against its preceding tier.
func resolvePaidHistory(history []invoiceSelection, b *entities.StripeBilling, knownPrice string) paidSubscriptionItem {
	var paid paidSubscriptionItem
	for i := len(history) - 1; i >= 0; i-- {
		invoice := history[i]
		preferred := b.ConfirmedPrice(invoice.invoiceID, "")
		if preferred == "" {
			preferred = invoice.changedPrice(paid.price, knownPrice)
		}
		if item := invoice.resolve(preferred); item.price != "" {
			item.anchorDay = paid.anchorDay
			paid = item
		}
		if invoice.anchorDay != 0 {
			paid.anchorDay = invoice.anchorDay
		}
	}
	return paid
}

func (selection invoiceSelection) changedPrice(previous, fallback string) string {
	if previous == "" || len(selection.discounts) != 2 || selection.prorations != 2 {
		return fallback
	}
	first, second := selection.discounts[0], selection.discounts[1]
	switch previous {
	case first.price:
		return second.price
	case second.price:
		return first.price
	}
	return fallback
}
