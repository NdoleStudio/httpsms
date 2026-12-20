package services

import (
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v87"
)

func TestStripeFinalizingDraftBlocksRelease(t *testing.T) {
	f := newStripeFixture(t)
	f.earlierDraft, f.finalizingDraft = true, true
	state := entities.StripeBilling{CustomerID: "cus_1", SubscriptionID: "sub_1"}
	settled, err := f.subscriptions.ledger.settled(t.Context(), &state, &stripe.Invoice{Status: "paid"})
	require.NoError(t, err)
	require.False(t, settled)
}

func TestStripeEarlierDraftBlocksSettlement(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.subscription, f.earlierDraft = "complete", "paid", "canceled", true
	require.NoError(t, f.event(t, "evt_deleted", "customer.subscription.deleted", "cus_1", false))
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.earlierDraft = false
	require.NoError(t, f.deleteUser(ctx, "owner"))
}

func TestStripeUnmappedPriceCannotKeepPaidAccess(t *testing.T) {
	for _, status := range []string{"unpaid", "canceled"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice = "complete", "paid"
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
			f.price, f.subscription, f.extraItem = "price_unknown", status, true
			require.NoError(t, f.event(t, "evt_end", "customer.subscription.updated", "cus_1", false))
			require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeCanceledDraftRenewal(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.payment, f.invoice = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	f.subscription, f.invoice, f.autoAdvance = "canceled", "draft", true
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.autoAdvance = false
	require.Error(t, f.deleteUser(ctx, "owner"), "the draft can still be finalized manually")
	f.invoice = "void"
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Portal)
	require.True(t, status.Checkout)
	require.False(t, status.Pending)
	_, err = f.Portal(ctx, "owner")
	require.NoError(t, err)
	require.NoError(t, f.deleteUser(ctx, "owner"))
}

func TestStripeCanceledOpenDebt(t *testing.T) {
	for _, tc := range []struct{ kind, status string }{
		{"invoice.updated", "paid"},
		{"invoice.voided", "void"},
		{"invoice.marked_uncollectible", "uncollectible"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := newStripeFixture(t)
			ctx := t.Context()
			f.checkout5KMonthly(t)
			f.session, f.subscription = "complete", "canceled"
			require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
			require.Error(t, f.deleteUser(ctx, "owner"))
			_, err := f.Checkout(ctx, "owner", "5k-monthly")
			require.Error(t, err)
			f.invoice = tc.status
			require.NoError(t, f.event(t, "evt_settlement", tc.kind, "cus_1", false))
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Empty(t, state.AttemptID)
			status, err := f.Status(ctx, "owner")
			require.NoError(t, err)
			require.False(t, status.Pending)
			require.True(t, status.Portal)
			require.NoError(t, f.deleteUser(ctx, "owner"))
		})
	}
}

func TestStripeCanceledCollectionStopsBeforeNextWebhook(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.subscription, f.autoAdvance = "complete", "canceled", true
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.autoAdvance = false
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	require.False(t, status.Checkout)
	f.invoice = "paid"
	status, err = f.Status(ctx, "owner")
	require.NoError(t, err)
	require.False(t, status.Pending)
	f.checkout5KMonthly(t)
	require.Equal(t, 1, f.customers)
}

func TestStripeCancellationPersistsOnLookupFailure(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.subscription, f.failInvoiceLookup = "canceled", true
	require.Error(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.True(t, state.Pending)
	require.Equal(t, "sub_1", state.SubscriptionID)
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.failInvoiceLookup = false
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.deleted", "cus_1", false))
	f.checkout5KMonthly(t)
}

func TestStripeEarlierInvoiceBlocksReleaseAndDeletion(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.subscription, f.invoice, f.earlierOpen = "complete", "canceled", "paid", true
	require.NoError(t, f.event(t, "evt_terminated", "customer.subscription.deleted", "cus_1", false))
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	_, err = f.Checkout(ctx, "owner", "5k-monthly")
	require.Error(t, err)
	require.Error(t, f.deleteUser(ctx, "owner"))
	f.earlierOpen = false
	require.NoError(t, f.deleteUser(ctx, "owner"))
}

func TestStripeLegacyPlanNames(t *testing.T) {
	f := newStripeFixture(t)
	for _, tc := range []struct {
		old, plan, price string
		limit            uint
	}{
		{"pro-monthly", "5k-monthly", "price_1", 5000},
		{"pro-yearly", "5k-yearly", "price_2", 5000},
		{"ultra-monthly", "10k-monthly", "price_3", 10000},
		{"ultra-yearly", "10k-yearly", "price_4", 10000},
	} {
		t.Run(tc.plan, func(t *testing.T) {
			legacy := entities.SubscriptionName(tc.old)
			plan := entities.SubscriptionName(tc.plan)
			require.Equal(t, tc.limit, legacy.Limit())
			require.Equal(t, tc.limit, plan.Limit())
			prices := f.checkout.prices
			require.Equal(t, tc.price, prices[plan])
			require.Equal(t, tc.old, string(prices.planForSubscription(tc.price, legacy)))
			require.Equal(t, tc.plan, string(prices.planForSubscription(tc.price, plan)))
		})
	}
}

func TestStripeExistingSubscriptionKeepsOriginalNamesOnRecovery(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	// This checkout predates the quota-based names.
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("plan", "pro-monthly").Error)
	f.session, f.invoice = "complete", "paid"
	require.NoError(t, f.event(t, "evt_existing", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameProMonthly, f.user(t).SubscriptionName)
	f.subscription, f.invoice = "unpaid", "open"
	require.NoError(t, f.event(t, "evt_unpaid", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.subscription, f.invoice, f.price, f.invoicePrice = "active", "paid", "price_3", "price_3"
	require.NoError(t, f.event(t, "evt_recovery", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameUltraMonthly, f.user(t).SubscriptionName)
}

func TestStripeUnpaidUpgrade(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.payment, f.invoice = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_created", "customer.subscription.created", "cus_1", false))
	f.price = "price_3"
	require.NoError(t, f.event(t, "evt_previous_invoice", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.invoicePrice, f.subscription, f.invoice = "price_3", "past_due", "open"
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.subscription, f.invoice = "active", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
	f.price = "price_unknown"
	require.Error(t, f.event(t, "evt_unknown", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
	f.price, f.owner = "price_3", "other"
	require.Error(t, f.event(t, "evt_mismatch", "customer.subscription.updated", "cus_1", false))
	f.owner, f.subscription, f.invoice = "owner", "unpaid", "open"
	require.NoError(t, f.event(t, "evt_unpaid", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.checkUnpaidPortalAccess(t)
	f.subscription, f.invoice = "active", "paid"
	require.NoError(t, f.event(t, "evt_recovery", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}
