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

	// Lemon Squeezy migrations have no checkout, paid Stripe invoice or catalog
	// price. Remember what was migrated until the subscription ends.
	LemonSubscriptionID string
	MigratedPriceID     string
	MigratedPeriodEnd   int64
}

func (b *StripeBilling) Migrated() bool {
	return b.LemonSubscriptionID != ""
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
