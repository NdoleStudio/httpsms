package entities

import "time"

// StripeBilling survives changes to the user's current entitlement.
type StripeBilling struct {
	UserID           UserID `gorm:"primaryKey"`
	CustomerID       string `gorm:"uniqueIndex:idx_stripe_customer,where:customer_id <> ''"`
	AttemptID        string
	AttemptAt        time.Time
	Plan             SubscriptionName
	SessionID        string
	SubscriptionID   string
	BillingAnchorDay int
	Pending          bool
}

func (b *StripeBilling) ReleaseAttempt() {
	*b = StripeBilling{UserID: b.UserID, CustomerID: b.CustomerID}
}

type StripeEvent struct {
	ID        string `gorm:"primaryKey"`
	CreatedAt time.Time
}
