package services

import (
	"strings"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/events"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestStripeConfiguration(t *testing.T) {
	for name, invalidate := range map[string]func(*StripeConfig){
		"production":          func(c *StripeConfig) { c.Environment = "production" },
		"unknown mode":        func(c *StripeConfig) { c.Mode = "typo" },
		"live key":            func(c *StripeConfig) { c.SecretKey = "sk_live_invalid" },
		"restricted live key": func(c *StripeConfig) { c.SecretKey = "rk_live_fixture" },
		"publishable key":     func(c *StripeConfig) { c.SecretKey = "pk_test_fixture" },
		"no webhook secret":   func(c *StripeConfig) { c.WebhookSecret = "" },
		"remote host":         func(c *StripeConfig) { c.WebURL = "https://localhost.example.org" },
		"path in origin":      func(c *StripeConfig) { c.WebURL = "http://localhost:3000/path" },
		"empty catalog":       func(c *StripeConfig) { c.PriceIDs = "{}" },
		"duplicate plan":      func(c *StripeConfig) { c.PriceIDs = `{"5k-monthly":"price_extra",` + stripePrices[1:] },
		"duplicate price":     func(c *StripeConfig) { c.PriceIDs = strings.Replace(stripePrices, "price_1", "price_2", 1) },
		"lifetime plan":       func(c *StripeConfig) { c.PriceIDs = strings.Replace(stripePrices, "5k-yearly", "pro-lifetime", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			config := stripeTestConfig()
			invalidate(&config)
			_, err := NewStripeService(&testLogger{}, nil, nil, config)
			require.Error(t, err)
		})
	}
	s, err := NewStripeService(nil, nil, nil, StripeConfig{})
	require.NoError(t, err)
	status, err := s.Status(t.Context(), "owner")
	require.NoError(t, err)
	require.False(t, status.Enabled)
	_, err = s.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
}

func liveStripeTestConfig() StripeConfig {
	config := stripeTestConfig()
	config.Environment, config.Mode = "production", StripeModeLive
	config.SecretKey, config.WebURL = "sk_live_fixture", "https://httpsms.com"
	return config
}

func TestStripeRestrictedKeys(t *testing.T) {
	for _, tc := range []struct {
		config StripeConfig
		key    string
	}{
		{stripeTestConfig(), "rk_test_fixture"},
		{liveStripeTestConfig(), "rk_live_fixture"},
	} {
		t.Run(tc.config.Mode, func(t *testing.T) {
			config := tc.config
			config.SecretKey = tc.key
			f := newStripeFixtureWithConfig(t, config)
			f.checkout5KMonthly(t)
		})
	}
}

func TestStripeLiveStartupDiagnostics(t *testing.T) {
	config := liveStripeTestConfig()
	config.SecretKey = "rk_live_fixture"
	config.WebURL = "http://httpsms.com"
	_, err := NewStripeService(&testLogger{}, nil, nil, config)
	require.ErrorContains(t, err, "STRIPE_WEB_URL")
	require.NotContains(t, err.Error(), config.SecretKey)
	require.NotContains(t, err.Error(), config.WebhookSecret)
}

func TestStripeLiveConfiguration(t *testing.T) {
	for name, invalidate := range map[string]func(*StripeConfig){
		"local":                func(c *StripeConfig) { c.Environment = "local" },
		"missing env":          func(c *StripeConfig) { c.Environment = "" },
		"test key":             func(c *StripeConfig) { c.SecretKey = "sk_test_fixture" },
		"restricted test key":  func(c *StripeConfig) { c.SecretKey = "rk_test_fixture" },
		"publishable key":      func(c *StripeConfig) { c.SecretKey = "pk_live_fixture" },
		"empty restricted key": func(c *StripeConfig) { c.SecretKey = "rk_live_" },
		"loopback":             func(c *StripeConfig) { c.WebURL = "http://localhost:3000" },
		"HTTP":                 func(c *StripeConfig) { c.WebURL = "http://httpsms.com" },
		"wrong host":           func(c *StripeConfig) { c.WebURL = "https://httpsms.com.example.org" },
	} {
		t.Run(name, func(t *testing.T) {
			config := liveStripeTestConfig()
			invalidate(&config)
			_, err := NewStripeService(&testLogger{}, nil, nil, config)
			require.Error(t, err)
		})
	}
}

func TestStripeLiveCheckout(t *testing.T) {
	f := newStripeFixtureWithConfig(t, liveStripeTestConfig())
	f.checkout5KMonthly(t)
	f.session, f.payment, f.invoice = "complete", "paid", "paid"
	require.ErrorIs(t, f.event(t, "evt_test", "invoice.paid", "cus_1", false), ErrStripeEvent)
	require.ErrorIs(t, f.signedEvent(t, "evt_mixed", "customer.subscription.updated", map[string]any{
		"id": "sub_1", "customer": "cus_1", "livemode": false,
	}, true), ErrStripeEvent)
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, f.event(t, "evt_live", "invoice.paid", "cus_1", true))
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
	url, err := f.Portal(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, "https://billing.stripe.com/session", url)
	f.live = false
	require.Error(t, f.event(t, "evt_wrong_account", "invoice.paid", "cus_1", true))
}

func TestStripeInvoices(t *testing.T) {
	f := newStripeFixture(t)
	_, err := f.Invoices(t.Context(), "owner")
	require.Equal(t, ErrStripeUnavailable, stacktrace.RootCause(err))

	require.NoError(t, f.db.Create(&entities.StripeBilling{UserID: "owner", CustomerID: "cus_1"}).Error)
	const paid = `{"id":"in_paid","customer":"cus_1","status":"paid","livemode":false,
		"parent":{"subscription_details":{"subscription":"sub_previous"}},
		"created":1700000000,"amount_paid":1100,"currency":"usd","total_taxes":[{"amount":70},{"amount":30}],
		"invoice_pdf":"https://invoice.stripe.com/i/acct_test/in_paid/pdf?s=test"}`
	f.paidInvoices = []string{paid, `{"id":"in_manual","customer":"cus_1","status":"paid"}`}
	invoices, err := f.Invoices(t.Context(), "owner")
	require.NoError(t, err)
	require.Len(t, invoices, 1)
	assert.Equal(t, "in_paid", invoices[0].ID)
	assert.Equal(t, "https://invoice.stripe.com/i/acct_test/in_paid/pdf?s=test", invoices[0].PDF)
	assert.Equal(t, int64(1100), invoices[0].AmountPaid)
	assert.Equal(t, int64(100), invoices[0].Tax)
	assert.Equal(t, "usd", invoices[0].Currency)
	assert.Equal(t, int64(1700000000), invoices[0].CreatedAt.Unix())

	for _, invalid := range []string{
		strings.Replace(paid, "cus_1", "cus_other", 1),
		strings.Replace(paid, "false", "true", 1),
		strings.Replace(paid, `"paid"`, `"open"`, 1),
	} {
		f.paidInvoices = []string{paid, invalid}
		invoices, err = f.Invoices(t.Context(), "owner")
		require.Error(t, err)
		assert.Empty(t, invoices)
	}
	f.failInvoiceLookup = true
	_, err = f.Invoices(t.Context(), "owner")
	require.Error(t, err)

	require.NoError(t, f.db.Model(&entities.User{}).Where("id = ?", "owner").Update("subscription_id", "12345").Error)
	f.failInvoiceLookup = false
	f.paidInvoices = []string{paid}
	invoices, err = f.Invoices(t.Context(), "owner")
	require.NoError(t, err)
	require.Len(t, invoices, 1)
	status, err := f.Status(t.Context(), "owner")
	require.NoError(t, err)
	assert.Equal(t, StripeStatus{Invoices: true}, status)
	_, err = f.Portal(t.Context(), "owner")
	require.Equal(t, ErrStripeUnavailable, stacktrace.RootCause(err))
}

func TestStripeUnrelatedInvoices(t *testing.T) {
	f := newStripeFixture(t)
	for _, parent := range []any{nil, map[string]any{"subscription_details": nil}} {
		require.NotPanics(t, func() {
			assert.NoError(t, f.signedEvent(t, "evt_one_off", "invoice.paid", map[string]any{"id": "in_other", "customer": "cus_1", "parent": parent}, false))
		})
	}
}

func TestStripeAmbiguousDeletionConflict(t *testing.T) {
	f := newStripeFixture(t)
	f.failCheckout = true
	_, err := f.Checkout(t.Context(), "owner", "5k-monthly")
	require.Error(t, err)
	require.NoError(t, f.db.Model(&entities.StripeBilling{}).Where("user_id = ?", "owner").Update("attempt_at", time.Now().Add(-25*time.Hour)).Error)
	f.checkoutPages = []string{"error"}
	require.Equal(t, ErrStripePending, stacktrace.RootCause(f.deleteUser(t.Context(), "owner")))
	require.False(t, f.customerDeleted)
	f.checkoutPages = nil
	require.NoError(t, f.deleteUser(t.Context(), "owner"))
	require.True(t, f.customerDeleted)
}

func TestStripeTransactionRetriesSerializationFailure(t *testing.T) {
	f := newStripeFixture(t)
	attempts := 0
	err := f.repo.Update(t.Context(), "owner", "evt_retry", func(_ *entities.User, b *entities.StripeBilling) error {
		attempts++
		if attempts == 1 {
			b.Pending = true
			return &pq.Error{Code: "40001"}
		}
		require.False(t, b.Pending)
		b.CustomerID = "cus_retry"
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	owner, err := f.repo.UserID(t.Context(), "cus_retry")
	require.NoError(t, err)
	require.Equal(t, entities.UserID("owner"), owner)
}

func TestStripeUnknownCustomerVsDatabaseError(t *testing.T) {
	f := newStripeFixture(t)
	require.NoError(t, f.event(t, "evt_other", "invoice.paid", "cus_other", false))
	require.NoError(t, f.db.Migrator().DropTable(&entities.StripeBilling{}))
	require.Error(t, f.event(t, "evt_unknown", "invoice.paid", "cus_other", false))
}

func TestStripeEvent(t *testing.T) {
	f := newStripeFixture(t)
	usage := entities.BillingUsage{
		ID: uuid.New(), UserID: "owner", SentMessages: 120,
		StartTimestamp: time.Now().UTC().Truncate(time.Second),
		EndTimestamp:   time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second),
	}
	require.NoError(t, f.db.Create(&usage).Error)
	f.checkout5KMonthly(t)
	f.checkPendingCheckoutEvents(t)
	f.checkPaymentRetry(t, usage)
	f.checkCancellationEvents(t)
}

func TestStripeDeletion(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	f.checkout5KMonthly(t)
	f.session = "complete"
	logger := &testLogger{}
	users := &UserService{stripe: f.StripeService, logger: logger, tracer: telemetry.NewOtelLogger("test", logger), repository: repositories.NewGormUserRepository(logger, telemetry.NewOtelLogger("test", logger), nil, f.db, nil)}
	require.ErrorContains(t, users.Delete(ctx, "test", "owner"), "billing is in progress")
	require.Equal(t, entities.SubscriptionNameFree, f.user(t).SubscriptionName)
	require.NoError(t, f.event(t, "evt_pending", "checkout.session.completed", "cus_1", false))
	require.Error(t, users.Delete(ctx, "test", "owner"))
	require.False(t, f.customerDeleted)
	f.subscription, f.invoice = "canceled", "void"
	require.NoError(t, f.event(t, "evt_failed", "checkout.session.async_payment_failed", "cus_1", false))
	require.NoError(t, f.deleteUser(ctx, "owner"))
	require.True(t, f.customerDeleted, "released attempts still have a Stripe customer")
	require.True(t, f.db.Find(&entities.User{}).RowsAffected == 0)

	open := newStripeFixture(t)
	open.checkout5KMonthly(t)
	require.NoError(t, open.deleteUser(ctx, "owner"))
	require.Equal(t, 1, open.expirations)
	require.True(t, open.customerDeleted)
}

func TestStripeDeletionAfterStoppingRenewal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		webhook  bool
		cancelAt int64
	}{
		{name: "period end", webhook: true},
		{name: "before cancellation webhook"},
		{name: "explicit end date", cancelAt: 2000000000, webhook: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStripeFixture(t)
			f.checkout5KMonthly(t)
			f.session, f.invoice, f.payment = "complete", "paid", "paid"
			require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))
			f.cancel, f.cancelAt = tc.cancelAt == 0, tc.cancelAt
			if tc.webhook {
				require.NoError(t, f.event(t, "evt_stop", "customer.subscription.updated", "cus_1", false))
				require.Nil(t, f.user(t).SubscriptionRenewsAt)
			}
			logger := &testLogger{}
			queue := &phoneNotificationEventQueue{}
			users := &UserService{
				stripe: f.StripeService, logger: logger, tracer: f.tracer,
				repository: repositories.NewGormUserRepository(logger, f.tracer, nil, f.db, nil),
				dispatcher: NewEventDispatcher(logger, f.tracer, nil, queue, PushQueueConfig{}),
			}
			users.mcpUsers = newTestMCPUserCache(t, users.repository)
			identity, err := users.mcpUsers.Load(t.Context(), "owner")
			require.NoError(t, err)
			require.False(t, identity.IsNoop())
			require.NoError(t, users.Delete(t.Context(), "/v1/users/me", "owner"))
			_, err = users.mcpUsers.Load(t.Context(), "owner")
			require.Error(t, err)
			require.True(t, f.customerDeleted)
			require.Len(t, queue.events, 1)
			require.Equal(t, events.UserAccountDeleted, queue.events[0].Type())
			require.Zero(t, f.db.Find(&entities.User{}).RowsAffected)
			require.Zero(t, f.db.Find(&entities.StripeBilling{}).RowsAffected)
		})
	}
}

func TestStripeDeletionRechecksScheduledCancellation(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.cancel = "complete", "paid", true
	require.NoError(t, f.event(t, "evt_stop", "customer.subscription.updated", "cus_1", false))
	f.earlierOpen = true
	require.ErrorIs(t, f.deleteUser(t.Context(), "owner"), ErrStripePending)
	f.earlierOpen, f.cancel = false, false
	require.ErrorIs(t, f.deleteUser(t.Context(), "owner"), ErrStripePending)
	f.cancelAt = 2000000001
	require.ErrorIs(t, f.deleteUser(t.Context(), "owner"), ErrStripePending)
	require.False(t, f.customerDeleted)
	require.Equal(t, entities.SubscriptionName5KMonthly, f.user(t).SubscriptionName)
}

func TestStripeCustomerDeletionFailurePreservesAccount(t *testing.T) {
	f := newStripeFixture(t)
	f.checkout5KMonthly(t)
	f.session = "expired"
	_, err := f.Status(t.Context(), "owner")
	require.NoError(t, err)

	disabled, err := NewStripeService(nil, f.tracer, f.repo, StripeConfig{})
	require.NoError(t, err)
	require.ErrorIs(t, disabled.deleteUser(t.Context(), "owner"), ErrStripePending)
	f.owner = "other"
	require.Error(t, f.deleteUser(t.Context(), "owner"))
	f.owner, f.live = "owner", true
	require.Error(t, f.deleteUser(t.Context(), "owner"))
	f.live, f.failCustomerDelete = false, true
	require.Error(t, f.deleteUser(t.Context(), "owner"))
	require.False(t, f.customerDeleted)
	require.Equal(t, entities.UserID("owner"), f.user(t).ID)
	owner, err := f.repo.UserID(t.Context(), "cus_1")
	require.NoError(t, err)
	require.Equal(t, entities.UserID("owner"), owner)

	f.failCustomerDelete = false
	require.NoError(t, f.deleteUser(t.Context(), "owner"))
	require.True(t, f.customerDeleted)
}

func TestStripeCustomerDeletionSurvivesTransactionRetry(t *testing.T) {
	f := newStripeFixtureWithConfig(t, liveStripeTestConfig())
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.cancel = "complete", "paid", true
	require.NoError(t, f.event(t, "evt_stopped", "customer.subscription.updated", "cus_1", true))
	retried := false
	require.NoError(t, f.db.Callback().Delete().Before("gorm:delete").Register("retry_after_stripe_delete", func(tx *gorm.DB) {
		if !retried {
			require.True(t, f.customerDeleted)
			retried = true
			f.failFetch = true // Stripe no longer has an active subscription to retrieve.
			tx.Error = &pq.Error{Code: "40001"}
		}
	}))
	require.NoError(t, f.deleteUser(t.Context(), "owner"))
	require.True(t, retried)
	require.Zero(t, f.db.Find(&entities.User{}).RowsAffected)
	require.Zero(t, f.db.Find(&entities.StripeBilling{}).RowsAffected)
}

func TestStripeProfileEditPreservesConcurrentPurchase(t *testing.T) {
	f := newStripeFixture(t)
	ctx := t.Context()
	stale := f.user(t)
	f.checkout5KMonthly(t)
	f.session, f.invoice, f.payment = "complete", "paid", "paid"
	require.NoError(t, f.event(t, "evt_paid", "invoice.paid", "cus_1", false))

	users := &UserService{stripe: f.StripeService}
	require.NoError(t, users.updateProfile(ctx, &stale, func(user *entities.User) {
		user.Timezone = "Europe/Paris"
	}))
	for _, user := range []entities.User{stale, f.user(t)} {
		require.Equal(t, "Europe/Paris", user.Timezone)
		require.Equal(t, entities.SubscriptionName5KMonthly, user.SubscriptionName)
		require.Equal(t, "sub_1", *user.SubscriptionID)
		require.Equal(t, int64(2000000000), user.SubscriptionRenewsAt.Unix())
	}
}

func TestStripeIgnoresStaleLemonEvents(t *testing.T) {
	id := "sub_stripe"
	repo := &notificationUserRepository{user: entities.User{
		ID: "owner", SubscriptionName: entities.SubscriptionName5KMonthly, SubscriptionID: &id,
	}}
	logger := &testLogger{}
	users := &UserService{repository: repo, logger: logger, tracer: telemetry.NewOtelLogger("test", logger)}
	ctx := t.Context()
	require.NoError(t, users.ExpireSubscription(ctx, &events.UserSubscriptionExpiredPayload{UserID: "owner", SubscriptionID: "123"}))
	require.Equal(t, entities.SubscriptionName5KMonthly, repo.user.SubscriptionName)
	require.NoError(t, users.StartSubscription(ctx, &events.UserSubscriptionCreatedPayload{UserID: "owner", SubscriptionID: "123"}))
	require.NoError(t, users.CancelSubscription(ctx, &events.UserSubscriptionCancelledPayload{UserID: "owner", SubscriptionID: "123"}))
	require.NoError(t, users.UpdateSubscription(ctx, &events.UserSubscriptionUpdatedPayload{UserID: "owner", SubscriptionID: "123", SubscriptionStatus: "active"}))
	require.Equal(t, "sub_stripe", *repo.user.SubscriptionID)
	_, err := users.GetSubscriptionUpdateURL(ctx, "owner")
	require.Error(t, err)
	require.Error(t, users.InitiateSubscriptionCancel(ctx, "owner"))
	invoices, err := users.GetSubscriptionPayments(ctx, "owner")
	require.NoError(t, err)
	require.Empty(t, invoices)
	_, err = users.GenerateReceipt(ctx, &UserInvoiceGenerateParams{UserID: "owner", SubscriptionInvoiceID: "in_stripe"})
	require.Error(t, err)
}
