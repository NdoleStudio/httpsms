package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/lemonsqueezy-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v87"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestStripeGuestCheckout(t *testing.T) {
	f := newStripeFixture(t)
	require.NoError(t, f.signedEvent(t, "evt_guest", "checkout.session.completed", map[string]any{
		"id": "cs_guest", "mode": "payment", "customer": nil, "subscription": nil,
	}, false))
}

func TestStripeRejectedCustomerReleasesReservation(t *testing.T) {
	for _, mode := range []string{"enabled", "disabled", "lemon"} {
		t.Run(mode, func(t *testing.T) {
			f := newStripeFixture(t)
			f.rejectCustomer = true
			_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.Error(t, err)
			if mode == "disabled" {
				f.checkout = nil
			}
			if mode != "lemon" {
				status, err := f.Status(t.Context(), "owner")
				require.NoError(t, err)
				require.False(t, status.Pending)
			}
			users := &UserService{stripe: f.StripeService, tracer: f.tracer}
			require.NoError(t, users.StartSubscription(t.Context(), &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "pro-monthly", SubscriptionID: "123"}))
			require.Equal(t, "123", *f.user(t).SubscriptionID)
		})
	}
}

func lostStripeCustomer(t *testing.T) (*stripeFixture, string) {
	t.Helper()
	f := newStripeFixture(t)
	f.failCustomer = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.NotEmpty(t, state.AttemptID)
	require.Empty(t, state.CustomerID)
	return f, state.AttemptID
}

func TestStripeCustomerRetrySurvivesStatusRefresh(t *testing.T) {
	f, attempt := lostStripeCustomer(t)
	status, err := f.Status(t.Context(), "owner")
	require.NoError(t, err)
	require.True(t, status.Checkout)
	f.failCustomer = false
	f.checkout5KMonthly(t)
	require.Equal(t, []string{"customer:" + attempt, "customer:" + attempt}, f.customerKeys)
	require.Equal(t, attempt, f.customerAttempt)
}

const listedCustomer = `{"id":"cus_1","metadata":{"user_id":"owner","attempt_id":%q}}`

func TestStripeRecoverCustomerOnCachedCreateError(t *testing.T) {
	f, attempt := lostStripeCustomer(t)
	f.customerPages = []string{fmt.Sprintf(listedCustomer, attempt)}
	f.checkout5KMonthly(t)
	require.Equal(t, []string{"customer:" + attempt, "customer:" + attempt}, f.customerKeys)
	require.Equal(t, 1, f.checkouts)
}

func TestStripeRecoverCustomerAfterReplayWindow(t *testing.T) {
	f, attempt := lostStripeCustomer(t)
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	f.customerPages = []string{
		`{"id":"cus_other","email":"test@example.org","metadata":{"user_id":"other"}}`,
		fmt.Sprintf(listedCustomer, attempt),
	}
	f.checkout5KMonthly(t)
	require.Len(t, f.customerKeys, 1, "do not replay a potentially pruned key")
	owner, err := f.repo.UserID(t.Context(), "cus_1")
	require.NoError(t, err)
	require.Equal(t, entities.UserID("owner"), owner)
	require.Equal(t, 1, f.checkouts)
}

func TestStripeAmbiguousCustomerKeepsReservation(t *testing.T) {
	f, attempt := lostStripeCustomer(t)
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	match := fmt.Sprintf(listedCustomer, attempt)
	for _, pages := range [][]string{
		{`{"id":"cus_other","metadata":{"user_id":"other"}}`, "error"},
		{`{"id":"cus_legacy","metadata":{"user_id":"owner"}}`},
		{strings.Replace(match, "owner", "other", 1)},
		{strings.Replace(match, `"id":`, `"livemode":true,"id":`, 1)},
		{match + "," + strings.Replace(match, "cus_1", "cus_2", 1)},
	} {
		f.customerPages = pages
		_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
		require.Error(t, err)
		require.Error(t, f.deleteUser(t.Context(), "owner"))
		var state entities.StripeBilling
		require.NoError(t, f.db.First(&state).Error)
		require.Equal(t, attempt, state.AttemptID)
		require.Empty(t, state.CustomerID)
		require.Len(t, f.customerKeys, 1)
		require.False(t, f.customerDeleted)
	}
}

func TestStripeStatusPreservesInFlightCustomerReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	var reserved string
	require.NoError(t, f.repo.Update(ctx, "owner", "", func(_ *entities.User, b *entities.StripeBilling) error {
		reserved = reserveCheckout(b, entities.SubscriptionName5KMonthly).nextAttempt
		return nil
	}))
	_, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.Zero(t, f.customerLookups)
	require.NoError(t, f.repo.Update(ctx, "owner", "", func(user *entities.User, b *entities.StripeBilling) error {
		_, err := f.checkout.advanceCheckout(ctx, user, b, entities.SubscriptionName5KMonthly, reserved)
		return err
	}))
	require.Equal(t, reserved, f.customerAttempt)
}

func TestStripeRecoverCustomerBeforeDeletion(t *testing.T) {
	f, attempt := lostStripeCustomer(t)
	disabled, err := NewStripeService(nil, f.tracer, f.repo, StripeConfig{})
	require.NoError(t, err)
	require.ErrorIs(t, disabled.deleteUser(t.Context(), "owner"), ErrStripePending)
	require.ErrorIs(t, f.deleteUser(t.Context(), "owner"), ErrStripePending)
	f.customerPages = []string{fmt.Sprintf(listedCustomer, attempt)}
	require.NoError(t, f.deleteUser(t.Context(), "owner"))
	require.True(t, f.customerDeleted)
	require.Len(t, f.customerKeys, 1)
	require.Zero(t, f.checkouts)
}

func TestStripeCustomerRetryStartsCheckoutWindow(t *testing.T) {
	f := newStripeFixture(t)
	f.failCustomer = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	var sdkErr *stripe.Error
	assert.ErrorAs(t, err, &sdkErr)
	assert.ErrorContains(t, err, "rate_limit")
	assert.NotContains(t, err.Error(), "private fixture data")
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	f.failCustomer = false
	url, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.NoError(t, err)
	require.NotEmpty(t, url)
	require.Len(t, f.customerKeys, 2)
	require.NotEqual(t, f.customerKeys[0], f.customerKeys[1])
	require.Positive(t, f.customerLookups)
}

func TestStripeExpiredReservation(t *testing.T) {
	for _, path := range []string{"status", "webhook", "lemon"} {
		t.Run(path, func(t *testing.T) {
			f := newStripeFixture(t)
			ctx := t.Context()
			f.checkout5KMonthly(t)
			f.session = "expired"
			switch path {
			case "status":
				_, err := f.Status(ctx, "owner")
				require.NoError(t, err)
			case "webhook":
				require.NoError(t, f.event(t, "evt_expired", "checkout.session.expired", "cus_1", false))
			case "lemon":
				users := &UserService{stripe: f.StripeService, tracer: f.tracer}
				require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}))
				require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
			}
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Empty(t, state.AttemptID)
			require.Equal(t, "cus_1", state.CustomerID)
		})
	}
}

func TestStripeDisabledReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	disabled, err := NewStripeService(nil, f.tracer, f.repo, StripeConfig{})
	require.NoError(t, err)
	status, err := disabled.Status(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, StripeStatus{Pending: true}, status)
	users := &UserService{stripe: disabled, tracer: f.tracer}
	creation := &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}
	require.Error(t, users.StartSubscription(ctx, creation))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)

	f.session = "expired"
	_, err = f.Status(ctx, "owner")
	require.NoError(t, err)
	status, err = disabled.Status(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, StripeStatus{}, status)
	require.NoError(t, users.StartSubscription(ctx, creation))
	require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
}

func TestStripeRejectedPriceReleasesAttempt(t *testing.T) {
	for _, param := range []string{"line_items[0][price]", "line_items", "managed_payments[enabled]"} {
		t.Run(param, func(t *testing.T) {
			f := newStripeFixture(t)
			f.rejectedParam = param
			_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.Error(t, err)
			if param == "managed_payments[enabled]" {
				require.ErrorContains(t, err, "Managed Payments")
			}
			f.rejectedParam, f.price = "", "price_3"
			url, err := f.Checkout(t.Context(), "owner", "10k-monthly")
			require.NoError(t, err)
			require.NotEmpty(t, url)
			require.Equal(t, 1, f.customers)
			require.Len(t, f.keys, 2)
			require.NotEqual(t, f.keys[0], f.keys[1])
		})
	}
}

func TestStripeLostCompletedSession(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprint("retry=", retry), func(t *testing.T) {
			f := newStripeFixture(t)
			f.failCheckout = true
			_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.Error(t, err)
			f.failCheckout, f.replayComplete, f.payment, f.invoice = false, true, "paid", "paid"
			if retry {
				_, err = f.Checkout(t.Context(), "owner", "5k-monthly")
				require.Error(t, err)
				status, err := f.Status(t.Context(), "owner")
				require.NoError(t, err)
				require.True(t, status.Pending)
				require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
			}
			require.NoError(t, f.event(t, "evt_completed", "checkout.session.completed", "cus_1", false))
			require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
			require.Len(t, f.keys, 2)
			require.Equal(t, f.keys[0], f.keys[1])
		})
	}
}

func lostStripeCheckout(t *testing.T, stale bool) (*stripeFixture, string) {
	t.Helper()
	f := newStripeFixture(t)
	f.failCheckout = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	f.checkoutLines = `{"data":[{"quantity":1,"price":{"id":"price_1"}}]}`
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.NotEmpty(t, state.AttemptID)
	require.Empty(t, state.SessionID)
	if stale {
		require.NoError(t, f.db.Model(&state).Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	}
	return f, state.AttemptID
}

const listedCheckout = `{"id":"cs_1","mode":"subscription","customer":"cus_1","metadata":{"user_id":"owner"},"client_reference_id":%q}`

func TestStripeRecoverMissingCheckout(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint("stale=", stale), func(t *testing.T) {
			f, attempt := lostStripeCheckout(t, stale)
			require.Equal(t, attempt, f.checkoutReference)
			f.checkouts = 1
			f.checkoutPages = []string{
				`{"id":"cs_other","customer":"cus_1","client_reference_id":"unrelated"}`,
				fmt.Sprintf(listedCheckout, attempt),
			}
			url, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			require.NoError(t, err)
			require.Equal(t, "https://checkout.stripe.com/1", url)
			var state entities.StripeBilling
			require.NoError(t, f.db.First(&state).Error)
			require.Equal(t, "cs_1", state.SessionID)
			if stale {
				require.Len(t, f.keys, 1, "a stale attempt must not retry the create request")
			}
		})
	}
}

func TestStripeRecoverCompletedCheckout(t *testing.T) {
	f, attempt := lostStripeCheckout(t, true)
	f.checkouts, f.session, f.payment, f.invoice = 1, "complete", "paid", "paid"
	f.checkoutPages = []string{fmt.Sprintf(listedCheckout, attempt)}
	status, err := f.Status(t.Context(), "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	require.False(t, status.Checkout)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, f.event(t, "evt_recovered", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	require.Len(t, f.keys, 1)
}

func TestStripeReplaceStaleCheckout(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprint("expired=", expired), func(t *testing.T) {
			f, attempt := lostStripeCheckout(t, true)
			if expired {
				f.checkouts, f.session = 1, "expired"
				f.checkoutPages = []string{fmt.Sprintf(listedCheckout, attempt)}
			}
			f.failCheckout = false
			f.checkout5KMonthly(t)
			require.Len(t, f.keys, 2)
			require.NotEqual(t, f.keys[0], f.keys[1])
			require.NotEqual(t, attempt, f.checkoutReference)
			require.Equal(t, 1, f.customers)
		})
	}
}

func TestStripeIncompleteCheckoutLookupKeepsReservation(t *testing.T) {
	f, attempt := lostStripeCheckout(t, true)
	matching := fmt.Sprintf(listedCheckout, attempt)
	for _, pages := range [][]string{
		{`{"id":"cs_other","customer":"cus_1","client_reference_id":"other"}`, "error"},
		{`{"id":"cs_legacy","customer":"cus_1","mode":"subscription","status":"complete","metadata":{"user_id":"owner"}}`},
		{strings.Replace(matching, "cus_1", "cus_other", 1)},
		{strings.Replace(matching, "owner", "other", 1)},
		{matching + "," + strings.Replace(matching, "cs_1", "cs_2", 1)},
	} {
		f.checkoutPages = pages
		_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
		require.Error(t, err)
		var state entities.StripeBilling
		require.NoError(t, f.db.First(&state).Error)
		require.Equal(t, attempt, state.AttemptID)
		require.Empty(t, state.SessionID)
		require.Len(t, f.keys, 1)
	}
}

func TestStripeStatusOnlyReleasesStaleMissingCheckout(t *testing.T) {
	f, attempt := lostStripeCheckout(t, false)
	_, err := f.Status(t.Context(), "owner")
	require.NoError(t, err)
	var state entities.StripeBilling
	require.NoError(t, f.db.First(&state).Error)
	require.Equal(t, attempt, state.AttemptID)
	require.NoError(t, f.db.Model(&state).Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	status, err := f.Status(t.Context(), "owner")
	require.NoError(t, err)
	require.True(t, status.Checkout)
	require.NoError(t, f.db.First(&state).Error)
	require.Empty(t, state.AttemptID)
	require.Equal(t, "cus_1", state.CustomerID)
	require.Len(t, f.keys, 1, "a status read must never create checkout")
}

func TestStripeCheckout(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	for _, plan := range []entities.SubscriptionName{"free", "pro-lifetime", "50k-yearly", "price_1"} {
		_, err := f.Checkout(ctx, "owner", plan)
		require.Error(t, err)
	}
	_, err := f.Portal(ctx, "owner")
	require.Error(t, err)
	for i, plan := range []entities.SubscriptionName{"5k-monthly", "5k-yearly", "10k-monthly", "10k-yearly", "20k-monthly", "20k-yearly", "50k-monthly", "100k-monthly", "200k-monthly"} {
		f.price = fmt.Sprintf("price_%d", i+1)
		first, err := f.Checkout(ctx, "owner", plan)
		require.NoError(t, err)
		retry, err := f.Checkout(ctx, "owner", plan)
		require.NoError(t, err)
		require.Equal(t, first, retry)
		require.Equal(t, fmt.Sprintf("https://checkout.stripe.com/%d", i+1), first)
		require.Equal(t, i, f.expirations)
	}
	require.Equal(t, 1, f.customers)
	require.Zero(t, f.checkoutLookups, "successful checkouts must not list sessions")
	require.Zero(t, f.customerLookups, "successful checkouts must not list customers")
	require.NotEqual(t, f.keys[0], f.keys[1])
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
}

func TestStripeCheckoutLostResponseAndConcurrentRetry(t *testing.T) {
	f := newStripeFixture(t)
	f.failCheckout = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	f.failCheckout = false
	checkStripeConcurrentRetry(t, f)
	require.Len(t, f.keys, 2)
	require.Equal(t, f.keys[0], f.keys[1])
	require.Equal(t, 1, f.customers, "a failed session request must not lose the customer association")
}

func checkStripeConcurrentRetry(t *testing.T, f *stripeFixture) {
	t.Helper()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			url, err := f.Checkout(t.Context(), "owner", "5k-monthly")
			assert.NoError(t, err)
			assert.Equal(t, "https://checkout.stripe.com/1", url)
		})
	}
	wg.Wait()
}

func TestStripePostgresConcurrency(t *testing.T) {
	dsn := os.Getenv("TEST_STRIPE_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL test database")
	}
	db, err := gorm.Open(postgres.Open(dsn))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	f := stripeFixtureDB(t, db, stripeTestConfig())
	defer db.Where("id = ?", "owner").Delete(&entities.User{})
	defer db.Where("user_id = ?", "owner").Delete(&entities.StripeBilling{})
	checkStripeConcurrentRetry(t, f)
	require.Equal(t, 1, f.customers)
	require.Equal(t, 1, f.checkouts)
}

func TestStripePendingBeforeWebhook(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	status, err := f.Status(ctx, "owner")
	require.NoError(t, err)
	require.True(t, status.Pending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	_, err = f.Checkout(ctx, "owner", "5k-yearly")
	require.Error(t, err)
	require.Equal(t, 1, f.checkouts)
}

func TestStripeWrongInitialPrice(t *testing.T) {
	for name, lines := range map[string]string{
		"missing":   `null`,
		"upsell":    `{"data":[{"quantity":1,"price":{"id":"price_9"}}]}`,
		"unknown":   `{"data":[{"quantity":1,"price":{"id":"price_unmapped"}}]}`,
		"quantity":  `{"data":[{"quantity":2,"price":{"id":"price_1"}}]}`,
		"live":      `{"data":[{"quantity":1,"price":{"id":"price_1","livemode":true}}]}`,
		"truncated": `{"has_more":true,"data":[{"quantity":1,"price":{"id":"price_1"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice, f.payment, f.checkoutLines = "complete", "paid", "paid", lines
			require.Error(t, f.event(t, "evt_mismatch", "invoice.paid", "cus_1", false))
			require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
		})
	}
}

func TestStripePlanChangedBeforeFirstDelivery(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	f.price, f.invoicePrice = "price_unknown", "price_unknown"
	require.Error(t, f.event(t, "evt_mismatch", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.price, f.invoicePrice = "price_3", "price_3"
	require.NoError(t, f.event(t, "evt_changed", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionName10KMonthly, f.user(t).SubscriptionName)
}

func TestStripeProviderReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	logger := &testLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	users := &UserService{stripe: f.StripeService, logger: logger, tracer: tracer, repository: repositories.NewGormUserRepository(logger, tracer, nil, f.db, nil)}
	f.checkout5KMonthly(t)
	require.ErrorIs(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}), ErrStripePending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.session, f.subscription = "complete", "incomplete"
	require.NoError(t, f.event(t, "evt_failure", "checkout.session.async_payment_failed", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.Error(t, users.Delete(ctx, "test", "owner"))
	f.subscription, f.invoice = "incomplete_expired", "void"
	require.NoError(t, f.event(t, "evt_expired", "customer.subscription.updated", "cus_1", false))
	require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionName: "ultra-yearly", SubscriptionID: "123"}))
	require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
	_, err := f.Checkout(ctx, "owner", "5k-monthly")
	require.Error(t, err)
	_, err = f.Portal(ctx, "owner")
	require.Error(t, err)
	require.NoError(t, f.event(t, "evt_late", "invoice.paid", "cus_1", false))
	require.Equal(t, entities.SubscriptionNameUltraYearly, f.user(t).SubscriptionName)
}

func TestStripeLemonCreationWaitsForReservation(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	status := "active"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, strings.HasSuffix(r.URL.Path, "/subscriptions/158"))
		w.Header().Set("Content-Type", "application/vnd.api+json")
		_, _ = fmt.Fprintf(w, `{"data":{"id":"158","type":"subscriptions","attributes":{"variant_name":"Pro monthly","status":%q,"renews_at":"2035-03-20T00:00:00Z","ends_at":"2035-03-20T00:00:00Z"}}}`, status)
	}))
	t.Cleanup(server.Close)
	users := &UserService{stripe: f.StripeService, tracer: f.tracer, lemonsqueezyClient: lemonsqueezy.New(lemonsqueezy.WithBaseURL(server.URL), lemonsqueezy.WithAPIKey("fixture"))}
	lemon := NewLemonsqueezyService(&testLogger{}, f.tracer, nil, nil, users)
	var request lemonsqueezy.WebhookRequestSubscription
	require.NoError(t, json.Unmarshal([]byte(`{"meta":{"custom_data":{"user_id":"owner"}},"data":{"id":"158","attributes":{"variant_name":"Pro monthly","status":"active"}}}`), &request))
	f.checkout5KMonthly(t)
	f.session = "complete"
	require.ErrorIs(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request), ErrStripePending)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	f.subscription, f.invoice = "incomplete_expired", "void"
	require.NoError(t, f.event(t, "evt_failed", "customer.subscription.deleted", "cus_1", false))
	status = "unpaid"
	require.Error(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	status = "cancelled"
	require.NoError(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	current := f.user(t)
	require.Equal(t, "158", *current.SubscriptionID)
	require.Nil(t, current.SubscriptionRenewsAt)
	require.NotNil(t, current.SubscriptionEndsAt)
	require.NoError(t, users.ExpireSubscription(ctx, &events.UserSubscriptionExpiredPayload{UserID: "owner", SubscriptionID: "158"}))
	status = "expired"
	require.NoError(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionID: "159", SubscriptionName: "ultra-monthly"}))
	status = "active"
	require.NoError(t, lemon.HandleSubscriptionCreatedEvent(ctx, "/lemonsqueezy/event", &request))
	require.Equal(t, "159", *f.user(t).SubscriptionID)
}
