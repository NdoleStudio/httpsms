package services

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v87"
)

func TestStripeZeroCreditProration(t *testing.T) {
	var invoice stripe.Invoice
	require.NoError(t, json.Unmarshal([]byte(`{"status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
			{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true,"proration_details":{"credited_items":{"invoice":"in_old"}}}},"pricing":{"price_details":{"price":"price_1"}}},
			{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}}}
		]}}`), &invoice))
	paid, err := (&stripeLedger{}).paidItem(t.Context(), &invoice, "price_1")
	require.NoError(t, err)
	require.Equal(t, "price_3", paid.price)
}

func TestStripeInvoiceItemProration(t *testing.T) {
	var invoice stripe.Invoice
	require.NoError(t, json.Unmarshal([]byte(`{"status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":1000,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_1","proration":false}},"pricing":{"price_details":{"price":"price_9"}}},
		{"amount":500,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_other","proration":true}},"pricing":{"price_details":{"price":"price_8"}}},
		{"amount":0,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_1","proration":true,"proration_details":{"credited_items":{"invoice":"in_old"}}}},"pricing":{"price_details":{"price":"price_1"}}},
		{"amount":500,"quantity":1,"parent":{"invoice_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}},"period":{"start":1800000000,"end":1900000000}}
	]}}`), &invoice))
	paid, err := (&stripeLedger{}).paidItem(t.Context(), &invoice, "price_3")
	require.NoError(t, err)
	require.Equal(t, "price_3", paid.price)
	require.Zero(t, paid.anchorDay)
}

func discountedChange(id, from, to string) string {
	return fmt.Sprintf(`{"id":%q,"customer":"cus_1","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":%q}}},
		{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":%q}}}
	]}}`, id, from, to)
}

func originalPayment(price string) string {
	return fmt.Sprintf(`{"id":"in_1","customer":"cus_1","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":1000,"quantity":1,"pricing":{"price_details":{"price":%q}}}
	]}}`, price)
}

func TestStripeFirstDeliveryAfterUnpaidSwitchBack(t *testing.T) {
	f := newStripeFixture(t)
	f.price, f.invoicePrice = "price_3", "price_3"
	_, err := f.Checkout(t.Context(), "owner", "10k-monthly")
	require.NoError(t, err)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_original", "invoice.paid", "cus_1", false))

	// The 5k downgrade was paid, but its first webhook arrives after the
	// subscription already shows a requested, unpaid switch back to 10k.
	f.discountedInvoiceID = "in_downgrade"
	f.paidInvoices = []string{discountedChange("in_downgrade", "price_3", "price_1"), originalPayment("price_3")}
	require.NoError(t, f.event(t, "evt_late", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, "price_1", state.PaidPriceID)
}

func TestStripePaidDowngradeCannotFundAnotherUpgrade(t *testing.T) {
	f := newStripeFixture(t)
	f.price, f.invoicePrice = "price_3", "price_3"
	_, err := f.Checkout(t.Context(), "owner", "10k-monthly")
	require.NoError(t, err)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_purchase", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)

	f.price, f.discountedInvoiceID = "price_1", "in_past0"
	f.paidInvoices = []string{discountedChange("in_past0", "price_3", "price_1"), originalPayment("price_3")}
	require.NoError(t, f.event(t, "evt_downgrade", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)

	f.price = "price_3"
	require.NoError(t, f.event(t, "evt_proposed", "customer.subscription.updated", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	require.NoError(t, f.event(t, "evt_delayed", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)

	f.discountedInvoiceID = "in_paid_upgrade"
	f.paidInvoices = append([]string{discountedChange("in_paid_upgrade", "price_1", "price_3")}, f.paidInvoices...)
	require.NoError(t, f.event(t, "evt_confirmed", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func TestStripeClassicProration(t *testing.T) {
	for _, amount := range []int{0, 500} {
		t.Run(fmt.Sprint(amount), func(t *testing.T) {
			f := newStripeFixture(t)
			f.paidInvoices = []string{discountedChange("in_change", "price_1", "price_3"), originalPayment("price_1")}
			var sub stripe.Subscription
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{
				"id":"sub_1","status":"active","items":{"data":[{"price":{"id":"price_3"},"quantity":1,"current_period_end":2000000000}]},
				"latest_invoice":{"id":"in_change","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
					{"amount":0,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_1"}}},
					{"amount":%d,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_3"}}}
				]}}}`, amount)), &sub))
			user := entities.User{SubscriptionName: entities.SubscriptionName5KMonthly}
			billing := entities.StripeBilling{SubscriptionID: "sub_1", CustomerID: "cus_1"}
			require.NoError(t, f.subscriptions.applySubscription(t.Context(), &user, &billing, &sub))
			require.Equal(t, entities.SubscriptionName10KMonthly, user.SubscriptionName)
		})
	}
}

func TestStripeInvoiceLinePagination(t *testing.T) {
	for _, status := range []string{"active", "past_due"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.price, f.invoice, f.subscription, f.paginated = "complete", "price_3", "paid", status, true
			if status == "past_due" {
				f.invoice = "open"
			}
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeFirstDeliveryAfterDiscountAndFailedUpgrade(t *testing.T) {
	for _, tc := range []struct {
		subtotal int
		want     entities.SubscriptionName
	}{
		{500, entities.SubscriptionName10KMonthly},
		{0, entities.SubscriptionName5KMonthly},
	} {
		t.Run(fmt.Sprint(tc.subtotal), func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.price, f.subscription, f.invoice = "complete", "price_5", "past_due", "open"
			f.discountedHistory, f.discountedSubtotal = true, tc.subtotal
			require.NoError(t, f.event(t, "evt_late", "invoice.payment_failed", "cus_1", false))
			require.Equal(t, tc.want, f.user(t).SubscriptionName)
		})
	}
}

func TestStripeDelayedPaidDowngrades(t *testing.T) {
	f := newStripeFixture(t)
	f.price, f.invoicePrice = "price_7", "price_7"
	_, err := f.Checkout(t.Context(), "owner", "50k-monthly")
	require.NoError(t, err)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_original", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName50KMonthly, f.user(t).SubscriptionName)

	f.paidInvoices = []string{
		discountedChange("in_3", "price_3", "price_5"),
		discountedChange("in_2", "price_7", "price_5"),
		originalPayment("price_7"),
	}
	f.price, f.subscription, f.invoice = "price_9", "past_due", "open"
	for _, event := range []string{"evt_failed", "evt_retry"} {
		require.NoError(t, f.event(t, event, "invoice.payment_failed", "cus_1", false))
		require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
	}
}

func TestStripeAmbiguousHistoricalDiscount(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.price, f.invoicePrice, f.invoice = "complete", "price_3", "price_3", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	f.price, f.subscription, f.invoice, f.discountedHistory = "price_5", "past_due", "open", true
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func TestStripeFailedIntervalChangeUsesPaidAnchorOnFirstDelivery(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.paidStart = time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC).Unix()
	f.paidEnd = time.Date(2026, time.February, 28, 0, 0, 0, 0, time.UTC).Unix()
	f.anchor = time.Date(2026, time.February, 4, 0, 0, 0, 0, time.UTC).Unix()
	f.session, f.price, f.invoice, f.subscription = "complete", "price_2", "open", "past_due"
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)
	require.Equal(t, f.paidEnd, f.user(t).SubscriptionRenewsAt.Unix())
	f.invoice, f.invoicePrice, f.subscription = "paid", "price_2", "active"
	require.NoError(t, f.event(t, "evt_recovered", "invoice.paid", "cus_1", false))
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 4, state.BillingAnchorDay)
}

func TestStripePaidProrationKeepsFullCycleAnchor(t *testing.T) {
	for _, tc := range []struct {
		name          string
		start, change time.Time
		day           int
	}{
		{"mid-month", time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC), 31},
		{"cross-month", time.Date(2025, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 30, 0, 0, 0, 0, time.UTC), 28},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.paidStart, f.prorationStart = tc.start.Unix(), tc.change.Unix()
			f.paidEnd = time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC).Unix()
			f.anchor = time.Date(2026, 2, 14, 0, 0, 0, 0, time.UTC).Unix()
			f.session, f.price, f.invoice, f.subscription = "complete", "price_2", "open", "past_due"
			require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Equal(t, tc.day, state.BillingAnchorDay)
			require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
		})
	}
}

func TestStripePaidHistoryReplacesOldAnchorAfterMissedChange(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice = "complete", "paid"
	f.anchor = time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC).Unix()
	require.NoError(t, f.event(t, "evt_purchase", "invoice.paid", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)

	f.paidStart = time.Date(2026, 2, 4, 0, 0, 0, 0, time.UTC).Unix()
	f.prorationStart = time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC).Unix()
	f.paidEnd = time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC).Unix()
	f.price, f.subscription, f.invoice = "price_5", "past_due", "open"
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 4, state.BillingAnchorDay)
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func TestStripeConfirmedLeapDaySurvivesPastDue(t *testing.T) {
	f := newStripeFixture(t)
	f.price, f.invoicePrice = "price_2", "price_2"
	_, err := f.Checkout(t.Context(), "owner", "5k-yearly")
	require.NoError(t, err)
	f.anchor = time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).Unix()
	f.session, f.invoice = "complete", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	f.invoice, f.subscription = "open", "past_due"
	f.paidInvoices = []string{`{"id":"in_1","customer":"cus_1","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":10000,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1"}},"pricing":{"price_details":{"price":"price_2"}},"period":{"start":1740700800,"end":1772236800}}
	]}}`}
	require.NoError(t, f.event(t, "evt_failed", "invoice.payment_failed", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 29, state.BillingAnchorDay)
}

func TestStripeLeapDaySurvivesPaidProrationAndFailedChange(t *testing.T) {
	f := newStripeFixture(t)
	f.price = "price_2"
	_, err := f.Checkout(t.Context(), "owner", "5k-yearly")
	require.NoError(t, err)
	f.session, f.payment = "complete", "paid"
	f.anchor = time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).Unix()
	const renewal = `{"id":"in_cycle","customer":"cus_1","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":10000,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1"}},"pricing":{"price_details":{"price":"price_2"}},"period":{"start":1740700800,"end":1772236800}}
	]}}`
	const upgrade = `{"id":"in_upgrade","customer":"cus_1","status":"paid","parent":{"subscription_details":{"subscription":"sub_1"}},"lines":{"data":[
		{"amount":5000,"quantity":1,"parent":{"subscription_item_details":{"subscription":"sub_1","proration":true}},"pricing":{"price_details":{"price":"price_4"}},"period":{"start":1750032000,"end":1772236800}}
	]}}`
	f.latestInvoice = renewal
	require.NoError(t, f.event(t, "evt_renewal", "invoice.paid", "cus_1", false))
	f.price, f.latestInvoice = "price_4", upgrade
	require.NoError(t, f.event(t, "evt_upgrade", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KYearly, f.user(t).SubscriptionName)

	f.price, f.subscription, f.latestInvoice = "price_5", "past_due", ""
	f.paidInvoices = []string{upgrade, renewal}
	require.NoError(t, f.event(t, "evt_unpaid", "invoice.payment_failed", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 29, state.BillingAnchorDay)
	require.Equal(t, "in_cycle", state.BillingAnchorInvoiceID)
	require.Equal(t, "in_upgrade", state.PaidInvoiceID)
	require.Equal(t, entities.SubscriptionName10KYearly, f.user(t).SubscriptionName)

	f.paidInvoices = nil
	f.paidStart = time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC).Unix()
	f.paidEnd = time.Date(2026, 4, 4, 0, 0, 0, 0, time.UTC).Unix()
	require.NoError(t, f.event(t, "evt_later_cycle", "invoice.payment_failed", "cus_1", false))
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 4, state.BillingAnchorDay)
	require.Equal(t, "in_original", state.BillingAnchorInvoiceID)
}

func TestStripeOriginalAnchorSurvivesShortMonth(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.anchor = time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC).Unix()
	f.session, f.invoice = "complete", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)
	f.anchor, f.invoice, f.subscription, f.paidHistory = 0, "open", "past_due", []string{"price_1"}
	require.NoError(t, f.event(t, "evt_retry", "invoice.payment_failed", "cus_1", false))
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, 31, state.BillingAnchorDay)
}

func TestStripePastDueUsesLastPaidPlan(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_first", "invoice.paid", "cus_1", false))
	f.subscription, f.invoice, f.price, f.invoicePrice = "past_due", "open", "price_3", "price_3"
	f.paidHistory = []string{"price_1", "price_3"}
	require.NoError(t, f.event(t, "evt_unpaid_upgrade", "invoice.payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	f.paidHistory = []string{"price_3", "price_1"}
	require.NoError(t, f.event(t, "evt_delayed_upgrade", "invoice.paid", "cus_1", false))
	user := f.user(t)
	require.Equal(t, entities.SubscriptionName10KMonthly, user.SubscriptionName)
	require.Equal(t, "past_due", *user.SubscriptionStatus)
	require.Equal(t, int64(1900000000), user.SubscriptionRenewsAt.Unix())
}

func TestStripeActiveDelayedFirstDelivery(t *testing.T) {
	for _, status := range []string{"open", "void"} {
		t.Run(status, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice, f.price, f.invoicePrice = "complete", status, "price_3", "price_3"
			f.paidHistory = []string{"price_1"}
			require.NoError(t, f.event(t, "evt_late", "invoice.paid", "cus_1", false))
			user := f.user(t)
			require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
			require.Equal(t, int64(1900000000), user.SubscriptionRenewsAt.Unix())
		})
	}
}
