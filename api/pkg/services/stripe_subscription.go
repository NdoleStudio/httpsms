package services

import (
	"context"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/stacktrace"
	"github.com/stripe/stripe-go/v87"
)

// stripeSubscriptions applies confirmed payment and cancellation decisions
// to the locked account and billing record.
type stripeSubscriptions struct {
	ledger stripeLedger
	prices stripeCatalog
}

func stripeTerminated(sub *stripe.Subscription) bool {
	return sub.Status == "canceled" || sub.Status == "incomplete_expired"
}

func (s *stripeSubscriptions) checkDeletion(ctx context.Context, b *entities.StripeBilling) error {
	sub, err := s.ledger.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot check subscription before deletion")
	}
	if !stripeTerminated(sub) && !stripeStopsBeforeRenewal(sub) {
		return ErrStripePending
	}
	settled, err := s.ledger.settled(ctx, b, sub.LatestInvoice)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot confirm settlement before deletion")
	}
	if !settled {
		return ErrStripePending
	}
	return nil
}

// Portal cancellations keep the subscription active through its paid period.
func stripeStopsBeforeRenewal(sub *stripe.Subscription) bool {
	if sub.Status != stripe.SubscriptionStatusActive && sub.Status != stripe.SubscriptionStatusTrialing {
		return false
	}
	if sub.CancelAt == 0 {
		return sub.CancelAtPeriodEnd
	}
	if sub.Items == nil || sub.Items.HasMore || len(sub.Items.Data) != 1 {
		return false
	}
	item := sub.Items.Data[0]
	return item != nil && sub.CancelAt > 0 && sub.CancelAt <= item.CurrentPeriodEnd
}

func (s *stripeSubscriptions) releaseIfSettled(ctx context.Context, b *entities.StripeBilling, invoice *stripe.Invoice) error {
	settled, err := s.ledger.settled(ctx, b, invoice)
	b.Pending = !settled
	if err != nil {
		return stacktrace.PropagateWithCodef(err, repositories.ErrCodeStripeSettlementPending, "cannot confirm settlement after termination")
	}
	if settled {
		b.ReleaseAttempt()
	}
	return nil
}

func (s *stripeSubscriptions) reconcile(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	sub, err := s.ledger.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot reconcile Stripe subscription")
	}
	return s.applySubscription(ctx, user, b, sub)
}

// adoptMigrated records what the Lemon customer already paid for, then applies
// the current Stripe state. The caller must reconcile again once this is saved.
func (s *stripeSubscriptions) adoptMigrated(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	sub, err := s.ledger.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot verify migrated subscription")
	}
	if stripeTerminated(sub) {
		user.SubscriptionID = &sub.ID // Reconciling ends access after the customer is claimed.
		return nil
	}
	item, err := s.singleItem(sub)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot identify migrated price")
	}
	b.MigratedPriceID, b.MigratedPeriodEnd = item.Price.ID, item.CurrentPeriodEnd
	if s.prices.planForSubscription(item.Price.ID, b.Plan) != "" {
		// The price already changed in Stripe. Only a paid invoice can grant its plan.
		b.MigratedPriceID = "lemon:" + b.LemonSubscriptionID
		history, err := s.ledger.paidHistory(ctx, b)
		if err != nil {
			return stacktrace.Propagatef(err, "cannot find the original migrated price")
		}
		if original := s.originalPrice(history, b); original != "" {
			b.MigratedPriceID = original
		}
	}
	if sub.LatestInvoice != nil && sub.LatestInvoice.Status != stripe.InvoiceStatusPaid {
		b.MigratedPeriodEnd = lemonPaidThrough(user, item.CurrentPeriodStart)
	}
	if err := s.applySubscription(ctx, user, b, sub); err != nil {
		return err
	}
	if hasLemonSubscription(user) {
		return stacktrace.NewErrorf("migrated Stripe subscription [%s] is not ready in state [%s]", sub.ID, sub.Status)
	}
	return nil
}

// originalPrice finds the price Lemon Squeezy created. It is the only one that
// is not in the catalog, and can appear in a paid renewal or a discounted change.
func (s *stripeSubscriptions) originalPrice(history []invoiceSelection, b *entities.StripeBilling) string {
	for _, invoice := range history {
		for _, item := range append([]paidSubscriptionItem{invoice.charge}, invoice.discounts...) {
			if item.price != "" && s.planFor(item.price, b) == "" {
				return item.price
			}
		}
	}
	return ""
}

// endMigrated ends access for a subscription whose customer cannot be linked.
// The account can then subscribe again with a customer of its own.
func (s *stripeSubscriptions) endMigrated(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	sub, err := s.ledger.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot verify migrated subscription")
	}
	if !stripeTerminated(sub) {
		return stacktrace.Propagatef(errStripeCustomerTaken, "cancel subscription [%s] in Stripe and resend this event once it ends", sub.ID)
	}
	endStripeAccess(user)
	return nil
}

func lemonPaidThrough(user *entities.User, fallback int64) int64 {
	switch {
	case user.SubscriptionRenewsAt != nil:
		return user.SubscriptionRenewsAt.Unix()
	case user.SubscriptionEndsAt != nil:
		return user.SubscriptionEndsAt.Unix()
	}
	return fallback
}

func (s *stripeSubscriptions) applySubscription(ctx context.Context, user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription) error {
	if stripeTerminated(sub) || sub.Status == "unpaid" {
		return s.revokeSubscription(ctx, user, b, sub)
	}
	item, err := s.subscriptionItem(sub, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot determine Stripe subscription item")
	}
	paid, err := s.confirmedItem(ctx, sub, item, b, user.SubscriptionName)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot determine paid Stripe plan")
	}
	if paid.price != "" {
		if err := s.grantSubscription(user, b, sub, item, paid); err != nil {
			return stacktrace.Propagatef(err, "cannot apply paid subscription")
		}
	}
	b.Pending = user.IsOnFreePlan()
	if !b.Pending {
		updateStripeStatus(user, sub, item.CurrentPeriodEnd)
	}
	return nil
}

func (s *stripeSubscriptions) revokeSubscription(ctx context.Context, user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription) error {
	endStripeAccess(user)
	b.Pending = false
	if stripeTerminated(sub) {
		return s.releaseIfSettled(ctx, b, sub.LatestInvoice)
	}
	return nil
}

func endStripeAccess(user *entities.User) {
	user.SubscriptionID, user.SubscriptionName, user.SubscriptionStatus = nil, entities.SubscriptionNameFree, nil
	user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, nil
}

func (s *stripeSubscriptions) singleItem(sub *stripe.Subscription) (*stripe.SubscriptionItem, error) {
	if sub.Items == nil || sub.Items.HasMore || len(sub.Items.Data) != 1 {
		return nil, stacktrace.NewErrorf("expected a single Stripe subscription price")
	}
	item := sub.Items.Data[0]
	if item == nil || item.Quantity != 1 || !stripePriceMatchesMode(item.Price, s.ledger.live) {
		return nil, stacktrace.NewErrorf("expected a single Stripe subscription price")
	}
	return item, nil
}

func (s *stripeSubscriptions) subscriptionItem(sub *stripe.Subscription, b *entities.StripeBilling) (*stripe.SubscriptionItem, error) {
	item, err := s.singleItem(sub)
	if err != nil {
		return nil, err
	}
	if s.planFor(item.Price.ID, b) == "" {
		return nil, stacktrace.NewErrorf("unknown Stripe price; check STRIPE_PRICE_IDS")
	}
	return item, nil
}

// Lemon Squeezy creates a separate price for each subscription it migrates.
func (s *stripeSubscriptions) planFor(price string, b *entities.StripeBilling) entities.SubscriptionName {
	if plan := s.prices.planForSubscription(price, b.Plan); plan != "" {
		return plan
	}
	if price != "" && price == b.MigratedPriceID {
		return b.Plan
	}
	return ""
}

func (s *stripeSubscriptions) confirmedItem(ctx context.Context, sub *stripe.Subscription, item *stripe.SubscriptionItem, b *entities.StripeBilling, current entities.SubscriptionName) (paidSubscriptionItem, error) {
	migrated := paidSubscriptionItem{price: b.MigratedPriceID, end: b.MigratedPeriodEnd}
	switch sub.Status {
	case "incomplete":
		return paidSubscriptionItem{}, nil
	case "trialing":
		if !b.Migrated() {
			return paidSubscriptionItem{}, stacktrace.NewErrorf("unsupported Stripe subscription status [%s]", sub.Status)
		}
		// Nothing is charged before the first renewal, so keep the Lemon plan.
		migrated.end = item.CurrentPeriodEnd
		return migrated, nil
	case "active":
		if sub.LatestInvoice == nil {
			return migrated, nil
		}
		// An unseen zero-value proration needs paid history, not the requested price.
		preferred := b.ConfirmedPrice(sub.LatestInvoice.ID, "")
		paid, err := s.ledger.paidItem(ctx, sub.LatestInvoice, preferred)
		if err != nil {
			return paidSubscriptionItem{}, stacktrace.Propagatef(err, "cannot read latest subscription invoice")
		}
		if paid.price == item.Price.ID {
			paid.end = item.CurrentPeriodEnd
			paid.anchorDay = stripeAnchorDay(sub, paid.anchorDay)
			return paid, nil
		}
	case "past_due":
	default:
		return paidSubscriptionItem{}, stacktrace.NewErrorf("unsupported Stripe subscription status [%s]", sub.Status)
	}
	// An active subscription can have an unpaid proration as its latest invoice.
	knownPrice := s.prices.price(current)
	if b.Migrated() && b.PaidPriceID != "" {
		knownPrice = b.PaidPriceID
	}
	paid, err := s.ledger.lastPaidItem(ctx, b, knownPrice)
	if err == nil && paid.price == "" {
		// The last payment was made through Lemon Squeezy.
		return migrated, nil
	}
	return paid, err
}

func (s *stripeSubscriptions) grantSubscription(user *entities.User, b *entities.StripeBilling, sub *stripe.Subscription, item *stripe.SubscriptionItem, paid paidSubscriptionItem) error {
	plan := s.planFor(paid.price, b)
	if plan == "" {
		return stacktrace.NewErrorf("unknown last paid subscription price")
	}
	if paid.end <= 0 {
		paid.end = item.CurrentPeriodEnd
	}
	if paid.end <= 0 {
		return stacktrace.NewErrorf("missing Stripe billing period")
	}
	if paid.anchorInvoiceID != "" {
		b.BillingAnchorInvoiceID = paid.anchorInvoiceID
	}
	if paid.anchorDay != 0 {
		b.BillingAnchorDay = paid.anchorDay
	} else if b.BillingAnchorDay == 0 && paid.price == item.Price.ID {
		b.BillingAnchorDay = stripeAnchorDay(sub, b.BillingAnchorDay)
	}
	b.PaidInvoiceID, b.PaidPriceID = paid.invoiceID, paid.price
	end := time.Unix(paid.end, 0).UTC()
	user.SubscriptionName = plan
	user.SubscriptionID = &sub.ID
	user.SubscriptionRenewsAt, user.SubscriptionEndsAt = &end, nil
	return nil
}

func stripeAnchorDay(sub *stripe.Subscription, fallback int) int {
	if cfg := sub.BillingCycleAnchorConfig; cfg != nil && cfg.DayOfMonth >= 1 && cfg.DayOfMonth <= 31 {
		return int(cfg.DayOfMonth)
	}
	if sub.BillingCycleAnchor > 0 {
		return time.Unix(sub.BillingCycleAnchor, 0).UTC().Day()
	}
	return fallback
}

func updateStripeStatus(user *entities.User, sub *stripe.Subscription, periodEnd int64) {
	status := string(sub.Status)
	if sub.CancelAtPeriodEnd || sub.CancelAt > 0 {
		status = "cancelled"
		if sub.CancelAt > 0 {
			periodEnd = sub.CancelAt
		}
		end := time.Unix(periodEnd, 0).UTC()
		user.SubscriptionRenewsAt, user.SubscriptionEndsAt = nil, &end
	}
	user.SubscriptionStatus = &status
}

func (s *stripeSubscriptions) refreshPendingSubscription(ctx context.Context, user *entities.User, b *entities.StripeBilling) error {
	if !b.Pending || !user.IsOnFreePlan() {
		return nil
	}
	sub, err := s.ledger.subscription(ctx, b)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot verify pending subscription")
	}
	if stripeTerminated(sub) {
		return s.releaseIfSettled(ctx, b, sub.LatestInvoice)
	}
	return nil
}
