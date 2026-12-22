package entities

import "time"

// StripeBilling survives changes to the user's current entitlement.
type StripeBilling struct {
	UserID                 UserID `gorm:"primaryKey"`
	CustomerID             string `gorm:"uniqueIndex:idx_stripe_customer,where:customer_id <> ''"`
	AttemptID              string
	AttemptAt              time.Time
	Plan                   SubscriptionName
	SessionID              string
	SubscriptionID         string
	PaidInvoiceID          string
	PaidPriceID            string
	BillingAnchorDay       int
	BillingAnchorInvoiceID string
	Pending                bool
}

// An unchanged invoice cannot establish a different tier just because the
// subscription's requested price changed after payment.
func (b *StripeBilling) ConfirmedPrice(invoiceID, fallback string) string {
	if invoiceID != "" && invoiceID == b.PaidInvoiceID && b.PaidPriceID != "" {
		return b.PaidPriceID
	}
	return fallback
}

func (b *StripeBilling) ReleaseAttempt() {
	*b = StripeBilling{UserID: b.UserID, CustomerID: b.CustomerID}
}

type StripeEvent struct {
	ID        string `gorm:"primaryKey"`
	CreatedAt time.Time
}
