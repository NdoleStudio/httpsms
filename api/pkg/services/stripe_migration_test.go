package services

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/stretchr/testify/require"
)

type stripeMigrationFixture struct {
	*stripeFixture
	lemon *LemonsqueezyService
}

func newStripeMigrationFixture(t *testing.T) *stripeMigrationFixture {
	t.Helper()
	f := newStripeFixture(t)
	f.migrated, f.owner, f.price, f.latestInvoice = true, "", "price_migrated", "null"
	require.NoError(t, f.db.Model(&entities.User{}).Where("id = ?", "owner").Updates(map[string]any{
		"subscription_id": "158", "subscription_name": entities.SubscriptionNameProMonthly,
		"subscription_status": "active", "subscription_renews_at": time.Unix(2000000000, 0).UTC(),
	}).Error)
	logger := &testLogger{}
	users := repositories.NewGormUserRepository(logger, f.tracer, nil, f.db)
	return &stripeMigrationFixture{
		stripeFixture: f,
		lemon:         NewLemonsqueezyService(logger, f.tracer, users, nil, &UserService{stripe: f.StripeService, tracer: f.tracer}),
	}
}

func (f *stripeMigrationFixture) migrate(t *testing.T, lemonID string) error {
	t.Helper()
	var request LemonsqueezyMigrationRequest
	require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"meta":{"event_name":"subscription_migrated","migration":{
		"stripe_subscription_id":"sub_1","stripe_customer_id":"cus_1","stripe_account_id":"acct_1","migrated_at":"2026-12-22T00:00:00Z"}},
		"data":{"id":%q,"attributes":{"status":"expired"}}}`, lemonID)), &request))
	return f.lemon.HandleSubscriptionMigratedEvent(t.Context(), &request)
}

func (f *stripeMigrationFixture) billing(t *testing.T) entities.StripeBilling {
	t.Helper()
	var billing entities.StripeBilling
	require.NoError(t, f.db.Where("user_id = ?", "owner").Limit(1).Find(&billing).Error)
	return billing
}

func (f *stripeMigrationFixture) requirePaid(t *testing.T, plan entities.SubscriptionName, renews int64) {
	t.Helper()
	user := f.user(t)
	require.Equal(t, plan, user.SubscriptionName)
	require.Equal(t, "sub_1", *user.SubscriptionID)
	require.NotNil(t, user.SubscriptionRenewsAt)
	require.Equal(t, renews, user.SubscriptionRenewsAt.Unix())
	require.Nil(t, user.SubscriptionEndsAt)
}

func migratedInvoice(id, status, price string) string {
	return fmt.Sprintf(`{"id":%q,"customer":"cus_1","status":%q,"parent":{"subscription_details":{"subscription":"sub_1"}},
		"lines":{"data":[{"amount":1000,"quantity":1,"pricing":{"price_details":{"price":%q}},"period":{"end":2000000000}}]}}`, id, status, price)
}

func TestStripeMigrationKeepsAccess(t *testing.T) {
	for _, tc := range []struct {
		name, status, invoice string
		renews                int64
	}{
		{"before the first Stripe invoice", "active", "null", 2000000000},
		{"trial until the next renewal", "trialing", "null", 2000000000},
		{"renewal invoice waiting for payment", "active", migratedInvoice("in_1", "open", "price_migrated"), 1990000000},
		{"renewal payment failed", "past_due", migratedInvoice("in_1", "open", "price_migrated"), 1990000000},
		{"first renewal already paid", "active", migratedInvoice("in_1", "paid", "price_migrated"), 2000000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.subscription, f.latestInvoice = tc.status, tc.invoice
			require.NoError(t, f.db.Model(&entities.User{}).Where("id = ?", "owner").Update("subscription_renews_at", time.Unix(tc.renews, 0).UTC()).Error)
			require.NoError(t, f.migrate(t, "158"))
			f.requirePaid(t, entities.SubscriptionNameProMonthly, tc.renews)
			require.Equal(t, tc.status, *f.user(t).SubscriptionStatus)
			require.Equal(t, "owner", f.owner, "the customer must be verifiable when the account is deleted")
			status, err := f.Status(t.Context(), "owner")
			require.NoError(t, err)
			require.True(t, status.Portal)
			require.False(t, status.Checkout)

			linked := f.billing(t)
			require.NoError(t, f.migrate(t, "158"), "a redelivered event must be acknowledged")
			require.Equal(t, linked, f.billing(t))
		})
	}
}

func TestStripeMigrationLifecycle(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.migrate(t, "158"))

	f.cancel = true
	require.NoError(t, f.event(t, "evt_cancel", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, int64(2000000000), f.user(t).SubscriptionEndsAt.Unix())
	require.Nil(t, f.user(t).SubscriptionRenewsAt)
	f.cancel = false
	require.NoError(t, f.event(t, "evt_resume", "customer.subscription.updated", "cus_1", false))
	f.requirePaid(t, entities.SubscriptionNameProMonthly, 2000000000)

	// An upgrade needs a paid invoice, even before the first Stripe renewal.
	f.price, f.latestInvoice = "price_3", migratedInvoice("in_1", "open", "price_3")
	require.NoError(t, f.event(t, "evt_upgrade", "customer.subscription.updated", "cus_1", false))
	f.requirePaid(t, entities.SubscriptionNameProMonthly, 2000000000)
	f.latestInvoice = migratedInvoice("in_1", "paid", "price_3")
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	f.requirePaid(t, entities.SubscriptionNameUltraMonthly, 2000000000)

	f.price = "price_unknown"
	require.Error(t, f.event(t, "evt_unknown", "customer.subscription.updated", "cus_1", false))

	f.subscription = "canceled"
	require.NoError(t, f.event(t, "evt_deleted", "customer.subscription.deleted", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.Equal(t, entities.StripeBilling{UserID: "owner", CustomerID: "cus_1"}, f.billing(t))
	require.NoError(t, f.migrate(t, "158"), "a late redelivery must not restore access")
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, f.deleteUser(t.Context(), "owner"))
	require.True(t, f.customerDeleted)
}

func TestStripeMigrationAlreadyCanceled(t *testing.T) {
	f := newStripeMigrationFixture(t)
	f.subscription = "canceled"
	require.NoError(t, f.migrate(t, "158"))
	require.Nil(t, f.user(t).SubscriptionID)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.Equal(t, entities.StripeBilling{UserID: "owner", CustomerID: "cus_1"}, f.billing(t))
}

func TestStripeMigrationUnpaidUpgradeBeforeLink(t *testing.T) {
	for _, status := range []string{"active", "past_due"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.subscription, f.price, f.latestInvoice = status, "price_3", migratedInvoice("in_1", "open", "price_3")
			require.NoError(t, f.migrate(t, "158"))
			f.requirePaid(t, entities.SubscriptionNameProMonthly, 2000000000)
			require.NotEqual(t, "price_3", f.billing(t).PaidPriceID)

			f.subscription, f.latestInvoice = "active", migratedInvoice("in_1", "paid", "price_3")
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			f.requirePaid(t, entities.SubscriptionNameUltraMonthly, 2000000000)
		})
	}
}

func TestStripeMigrationUnpaidPriceChangeAfterPaidRenewal(t *testing.T) {
	for price, plan := range map[string]entities.SubscriptionName{
		"price_1": entities.SubscriptionNameProMonthly, // Same plan at the catalog price.
		"price_3": entities.SubscriptionNameUltraMonthly,
	} {
		t.Run(string(plan), func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.price, f.latestInvoice = price, migratedInvoice("in_2", "open", price)
			f.paidInvoices = []string{migratedInvoice("in_1", "paid", "price_migrated")}
			require.NoError(t, f.migrate(t, "158"))
			f.requirePaid(t, entities.SubscriptionNameProMonthly, 2000000000)

			f.latestInvoice = migratedInvoice("in_2", "paid", price)
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			f.requirePaid(t, plan, 2000000000)
		})
	}
}

// Stripe events sent before the link commits have no owner and are not resent.
func TestStripeMigrationCanceledWhileLinking(t *testing.T) {
	for _, failRefresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh fails %t", failRefresh), func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.onClaim = func() { f.subscription, f.failFetch = "canceled", failRefresh }
			err := f.migrate(t, "158")
			if failRefresh {
				require.Error(t, err, "Lemon Squeezy must send the event again")
				f.failFetch, f.onClaim = false, nil
				err = f.migrate(t, "158")
			}
			require.NoError(t, err)
			require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
			require.Equal(t, entities.StripeBilling{UserID: "owner", CustomerID: "cus_1"}, f.billing(t))
		})
	}
}

func TestStripeMigrationClaimsCustomerAfterEnding(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.migrate(t, "158"))
	f.subscription = "canceled"
	require.NoError(t, f.event(t, "evt_deleted", "customer.subscription.deleted", "cus_1", false))
	f.owner = "" // The subscription ended before the customer was claimed.
	require.NoError(t, f.migrate(t, "158"))
	require.Equal(t, "owner", f.owner)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
}

func TestStripeMigrationDeletion(t *testing.T) {
	for _, status := range []string{"active", "trialing"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.subscription = status
			require.NoError(t, f.migrate(t, "158"))
			require.ErrorIs(t, f.deleteUser(t.Context(), "owner"), ErrStripePending)
			f.cancel = true
			require.NoError(t, f.deleteUser(t.Context(), "owner"))
			require.True(t, f.customerDeleted)
		})
	}
}

// Deleting a Stripe customer cancels every subscription it has.
func TestStripeMigrationDeletionKeepsOtherSubscriptions(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.migrate(t, "158"))
	f.subscription = "canceled"
	require.NoError(t, f.event(t, "evt_deleted", "customer.subscription.deleted", "cus_1", false))
	f.otherSubscription = `,{"id":"sub_2","status":"active"}`
	require.ErrorIs(t, f.deleteUser(t.Context(), "owner"), ErrStripePending)
	require.False(t, f.customerDeleted)
	f.otherSubscription = `,{"id":"sub_2","status":"canceled"}`
	require.NoError(t, f.deleteUser(t.Context(), "owner"))
	require.True(t, f.customerDeleted)
}

func TestStripeMigrationSharedCustomer(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.db.Create(&entities.StripeBilling{UserID: "other", CustomerID: "cus_1"}).Error)
	require.Error(t, f.migrate(t, "158"))
	require.Empty(t, f.owner, "a rejected link must not claim the other account's customer")
	require.Equal(t, "158", *f.user(t).SubscriptionID)
}

// The event can be resent once the subscription has ended, so the account can
// subscribe again with its own customer.
func TestStripeMigrationEndsWithoutUsableCustomer(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("customer deleted %t", deleted), func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.owner, f.customerDeleted = "other", deleted
			require.Error(t, f.migrate(t, "158"))
			require.Equal(t, "158", *f.user(t).SubscriptionID)

			f.subscription = "canceled"
			require.NoError(t, f.migrate(t, "158"))
			require.Empty(t, f.billing(t).CustomerID)
			require.Equal(t, "other", f.owner)
			status, err := f.Status(t.Context(), "owner")
			require.NoError(t, err)
			require.True(t, status.Checkout)

			require.NoError(t, f.migrate(t, "158"), "a redelivery must be acknowledged")
			require.Error(t, f.migrate(t, "999"))
		})
	}
}

func TestStripeMigrationUnrelatedSubscription(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.migrate(t, "158"))
	require.Error(t, f.migrate(t, "999"), "a linked customer does not prove this subscription was handled")
	f.requirePaid(t, entities.SubscriptionNameProMonthly, 2000000000)
}

func TestStripeMigrationDiscountedFirstChange(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.migrate(t, "158"))
	f.price, f.latestInvoice = "price_3", discountedChange("in_1", "price_migrated", "price_3")
	f.paidInvoices = []string{f.latestInvoice}
	require.NoError(t, f.event(t, "evt_change", "customer.subscription.updated", "cus_1", false))
	f.requirePaid(t, entities.SubscriptionNameUltraMonthly, 2000000000)
}

func TestStripeMigrationDiscountedChangeBeforeLink(t *testing.T) {
	upgrade := discountedChange("in_1", "price_migrated", "price_3")
	for _, tc := range []struct {
		name, price, latest string
		paid                []string
		plan                entities.SubscriptionName
	}{
		{"upgrade", "price_3", upgrade, []string{upgrade}, entities.SubscriptionNameUltraMonthly},
		{"upgrade then downgrade", "price_1", discountedChange("in_2", "price_3", "price_1"), []string{discountedChange("in_2", "price_3", "price_1"), upgrade}, entities.SubscriptionNameProMonthly},
		{"upgrade then unpaid downgrade", "price_1", migratedInvoice("in_2", "open", "price_1"), []string{upgrade}, entities.SubscriptionNameUltraMonthly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			f.price, f.latestInvoice, f.paidInvoices = tc.price, tc.latest, tc.paid
			require.NoError(t, f.migrate(t, "158"))
			f.requirePaid(t, tc.plan, 2000000000)
		})
	}
}

func TestStripeMigrationReplacesFormerCustomer(t *testing.T) {
	f := newStripeMigrationFixture(t)
	require.NoError(t, f.db.Create(&entities.StripeBilling{UserID: "owner", CustomerID: "cus_former"}).Error)
	require.NoError(t, f.migrate(t, "158"))
	require.Equal(t, "cus_1", f.billing(t).CustomerID)
	f.requirePaid(t, entities.SubscriptionNameProMonthly, 2000000000)
}

func TestStripeMigrationRejectsUnverifiedLink(t *testing.T) {
	for _, tc := range []struct {
		name, lemonID string
		change        func(*testing.T, *stripeMigrationFixture)
	}{
		{"unknown Lemon subscription", "999", nil},
		{"customer belongs to another account", "158", func(_ *testing.T, f *stripeMigrationFixture) { f.owner = "other" }},
		{"different Stripe mode", "158", func(_ *testing.T, f *stripeMigrationFixture) { f.live = true }},
		{"unpaid initial subscription", "158", func(_ *testing.T, f *stripeMigrationFixture) { f.subscription = "incomplete" }},
		{"Stripe lookup failure", "158", func(_ *testing.T, f *stripeMigrationFixture) { f.failFetch = true }},
		{"checkout in progress", "158", func(t *testing.T, f *stripeMigrationFixture) {
			require.NoError(t, f.db.Create(&entities.StripeBilling{UserID: "owner", CustomerID: "cus_1", AttemptID: "attempt"}).Error)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStripeMigrationFixture(t)
			if tc.change != nil {
				tc.change(t, f)
			}
			billing := f.billing(t)
			require.Error(t, f.migrate(t, tc.lemonID))
			require.Equal(t, "158", *f.user(t).SubscriptionID)
			require.Equal(t, entities.SubscriptionNameProMonthly, f.user(t).SubscriptionName)
			require.Equal(t, billing, f.billing(t))
		})
	}
}
