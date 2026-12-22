package repositories

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func newBillingUsageTestRepository(t *testing.T, dialect gorm.Dialector) (*gorm.DB, BillingUsageRepository) {
	t.Helper()
	db, err := gorm.Open(dialect)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.BillingUsage{}))
	logger := &messageThreadTestLogger{}
	return db, NewGormBillingUsageRepository(logger, telemetry.NewOtelLogger("test", logger), db)
}

func TestBillingUsageIncrementRetriesSerializationFailure(t *testing.T) {
	db, repo := newBillingUsageTestRepository(t, gormlite.Open(":memory:"))
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, db.Create(&entities.BillingUsage{
		ID: uuid.New(), UserID: "owner", SentMessages: 20, ReceivedMessages: 10,
		StartTimestamp: now.Add(-time.Hour), EndTimestamp: now.Add(time.Hour),
	}).Error)
	attempts := 0
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("abort_first_update", func(tx *gorm.DB) {
		attempts++
		if attempts == 1 {
			tx.Error = &pq.Error{Code: "40001"}
		}
	}))
	usage, err := repo.RegisterSentMessage(t.Context(), now, "owner")
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	require.Equal(t, uint(21), usage.SentMessages)
	require.Equal(t, uint(10), usage.ReceivedMessages)
}

func TestBillingUsageConcurrentAnchorChange(t *testing.T) {
	dsn := os.Getenv("TEST_BILLING_USAGE_SQL_DSN")
	if dsn == "" {
		t.Skip("set TEST_BILLING_USAGE_SQL_DSN to an isolated PostgreSQL database")
	}
	db, repo := newBillingUsageTestRepository(t, postgres.Open(dsn))
	now := time.Now().UTC()
	user := entities.User{
		ID:               entities.UserID(uuid.NewString()),
		APIKey:           uuid.NewString(),
		CreatedAt:        now.Add(-24 * time.Hour),
		SubscriptionName: entities.SubscriptionNameProMonthly,
	}
	require.NoError(t, db.Create(&user).Error)
	t.Cleanup(func() {
		require.NoError(t, db.Where("user_id = ?", user.ID).Delete(&entities.BillingUsage{}).Error)
		require.NoError(t, db.Delete(&user).Error)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx := db.WithContext(ctx).Begin()
	defer tx.Rollback()
	renewal := now.Truncate(24 * time.Hour)
	require.NoError(t, tx.Model(&user).Update("subscription_renews_at", renewal).Error)

	results := make(chan error, 3)
	var sent, received, current *entities.BillingUsage
	go func() {
		var err error
		sent, err = repo.RegisterSentMessage(ctx, now, user.ID)
		results <- err
	}()
	go func() {
		var err error
		received, err = repo.RegisterReceivedMessage(ctx, now, user.ID)
		results <- err
	}()
	go func() {
		var err error
		current, err = repo.GetCurrent(ctx, user.ID)
		results <- err
	}()

	// Release the anchor change only after all three operations have missed
	// the window and are waiting for the user row.
	require.Eventually(t, func() bool {
		var waiting int64
		err := db.WithContext(ctx).Table("pg_stat_activity").
			Where("datname = current_database() AND wait_event_type = ?", "Lock").
			Count(&waiting).Error
		return err == nil && waiting == 3
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit().Error)
	for range 3 {
		require.NoError(t, <-results)
	}

	var rows []entities.BillingUsage
	require.NoError(t, db.Where("user_id = ?", user.ID).Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, current.ID, rows[0].ID)
	assert.Equal(t, renewal, rows[0].StartTimestamp.UTC())
	assert.Equal(t, uint(1), rows[0].SentMessages)
	assert.Equal(t, uint(1), rows[0].ReceivedMessages)
	assert.ElementsMatch(t, []uint{1, 2}, []uint{sent.TotalMessages(), received.TotalMessages()})
}

func TestBillingUsageStripeAnchor(t *testing.T) {
	db, repo := newBillingUsageTestRepository(t, gormlite.Open(":memory:"))
	require.NoError(t, db.AutoMigrate(&entities.StripeBilling{}))
	subscriptionID := "sub_current"
	renewal := time.Date(2026, time.February, 28, 0, 0, 0, 0, time.UTC)
	user := entities.User{
		ID: "owner", SubscriptionName: entities.SubscriptionNameProMonthly,
		SubscriptionID: &subscriptionID, SubscriptionRenewsAt: &renewal,
	}
	require.NoError(t, db.Create(&user).Error)
	require.NoError(t, db.Create(&entities.StripeBilling{
		UserID: user.ID, SubscriptionID: subscriptionID, BillingAnchorDay: 31,
	}).Error)
	purchase := time.Date(2026, time.January, 31, 0, 0, 0, 0, time.UTC)
	first, err := repo.RegisterSentMessage(t.Context(), purchase, user.ID)
	require.NoError(t, err)
	require.Equal(t, user.ID, first.UserID)
	require.Equal(t, uint(1), first.SentMessages)
	require.Equal(t, purchase, first.StartTimestamp)
	_, err = repo.RegisterSentMessage(t.Context(), renewal, user.ID)
	require.NoError(t, err)
	updated, err := repo.RegisterReceivedMessage(t.Context(), time.Date(2026, time.March, 30, 0, 0, 0, 0, time.UTC), user.ID)
	require.NoError(t, err)
	require.Equal(t, renewal, updated.StartTimestamp)
	require.Equal(t, uint(1), updated.SentMessages)
	require.Equal(t, uint(1), updated.ReceivedMessages)

	// After switching subscriptions, neither the old anchor nor another
	// account's state should override the user's renewal day.
	require.NoError(t, db.Model(&user).Update("subscription_id", "sub_new").Error)
	require.NoError(t, db.Create(&entities.StripeBilling{
		UserID: "other", SubscriptionID: "sub_new", BillingAnchorDay: 16,
	}).Error)
	_, err = repo.RegisterSentMessage(t.Context(), time.Date(2026, time.May, 30, 0, 0, 0, 0, time.UTC), user.ID)
	require.NoError(t, err)

	var rows []entities.BillingUsage
	require.NoError(t, db.Order("start_timestamp").Find(&rows).Error)
	require.Len(t, rows, 3)
	assert.Equal(t, purchase, rows[0].StartTimestamp)
	assert.Equal(t, renewal, rows[1].StartTimestamp)
	assert.Equal(t, time.Date(2026, time.March, 30, 23, 59, 59, 0, time.UTC), rows[1].EndTimestamp)
	assert.Equal(t, time.Date(2026, time.May, 28, 0, 0, 0, 0, time.UTC), rows[2].StartTimestamp)
}

func billingDate(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC)
}

func TestBillingUsageAnchorChange(t *testing.T) {
	date := billingDate
	oldRenewal, newRenewal := date(time.December, 31), date(time.December, 15)
	for _, tc := range []struct {
		name       string
		createdDay int
		before     *time.Time
		after      *time.Time
	}{
		{"purchase", 31, nil, &newRenewal},
		{"interval change", 4, &oldRenewal, &newRenewal},
		{"scheduled cancellation", 4, &oldRenewal, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, repo := newBillingUsageTestRepository(t, gormlite.Open(":memory:"))
			user := entities.User{
				ID:                   "owner",
				CreatedAt:            time.Date(2025, time.December, tc.createdDay, 0, 0, 0, 0, time.UTC),
				SubscriptionName:     entities.SubscriptionNameProMonthly,
				SubscriptionRenewsAt: tc.before,
			}
			if tc.before == nil {
				user.SubscriptionName = entities.SubscriptionNameFree
			} else if tc.after == nil {
				user.SubscriptionName = entities.SubscriptionNameProYearly
			}
			require.NoError(t, db.Create(&user).Error)
			sent := func(timestamp time.Time) {
				t.Helper()
				_, err := repo.RegisterSentMessage(ctx, timestamp, user.ID)
				require.NoError(t, err)
			}
			received := func(timestamp time.Time) {
				t.Helper()
				_, err := repo.RegisterReceivedMessage(ctx, timestamp, user.ID)
				require.NoError(t, err)
			}
			sent(date(time.January, 31))

			user.SubscriptionName, user.SubscriptionRenewsAt = entities.SubscriptionNameProYearly, tc.after
			if tc.after == nil {
				user.SubscriptionEndsAt = &oldRenewal
			}
			require.NoError(t, db.Save(&user).Error)
			sent(date(time.February, 28))
			received(date(time.February, 24))
			received(date(time.March, 31).Add(-time.Millisecond))
			sent(date(time.March, 31))
			// An out-of-order event can also create the window before the first stored one.
			received(date(time.January, 20))

			// The first gap after the old window ends is a partial cycle. All
			// subsequent usage must follow the new anchor, even without a break.
			sent(date(time.May, 20))
			received(date(time.May, 2))
			anchor := tc.createdDay
			if tc.after != nil {
				anchor = 15
			}

			assertBillingWindows(t, db, anchor)
		})
	}
}

func assertBillingWindows(t *testing.T, db *gorm.DB, anchor int) {
	t.Helper()
	date := billingDate
	var rows []entities.BillingUsage
	require.NoError(t, db.Order("start_timestamp").Find(&rows).Error)
	expected := []struct {
		start, next    time.Time
		sent, received uint
	}{
		{date(time.January, anchor), date(time.January, 31), 0, 1},
		{date(time.January, 31), date(time.February, 28), 1, 1},
		{date(time.February, 28), date(time.March, anchor), 1, 0},
		{date(time.March, anchor), date(time.April, anchor), 1, 1},
		{date(time.April, anchor), date(time.May, anchor), 0, 1},
		{date(time.May, anchor), date(time.June, anchor), 1, 0},
	}
	require.Len(t, rows, len(expected))
	for i, row := range rows {
		assert.Equal(t, expected[i].start, row.StartTimestamp)
		assert.Equal(t, expected[i].next.Add(-time.Second), row.EndTimestamp)
		assert.Equal(t, expected[i].sent, row.SentMessages)
		assert.Equal(t, expected[i].received, row.ReceivedMessages)
	}
}

func TestComputeBillingCycle(t *testing.T) {
	tests := []struct {
		name      string
		now       time.Time
		anchorDay int
		wantStart time.Time
		wantEnd   time.Time
	}{
		{
			name:      "anchor day 1 (same as calendar month)",
			now:       time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC),
			anchorDay: 1,
			wantStart: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 15, now is after anchor",
			now:       time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC),
			anchorDay: 15,
			wantStart: time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 6, 14, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 15, now is before anchor",
			now:       time.Date(2026, 5, 10, 10, 0, 0, 0, time.UTC),
			anchorDay: 15,
			wantStart: time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 5, 14, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 15, now is exactly on anchor",
			now:       time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC),
			anchorDay: 15,
			wantStart: time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 6, 14, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 31 in February (clamped to 28)",
			now:       time.Date(2026, 2, 15, 10, 0, 0, 0, time.UTC),
			anchorDay: 31,
			wantStart: time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 2, 27, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "day 31 before the March anchor follows a short month",
			now:       time.Date(2026, 3, 30, 10, 0, 0, 0, time.UTC),
			anchorDay: 31,
			wantStart: time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 3, 30, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 31 in March (not clamped)",
			now:       time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC),
			anchorDay: 31,
			wantStart: time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 4, 29, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 29 in February leap year",
			now:       time.Date(2024, 2, 29, 10, 0, 0, 0, time.UTC),
			anchorDay: 29,
			wantStart: time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2024, 3, 28, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "anchor day 29 in February non-leap year (clamped to 28)",
			now:       time.Date(2026, 2, 28, 10, 0, 0, 0, time.UTC),
			anchorDay: 29,
			wantStart: time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 3, 28, 23, 59, 59, 0, time.UTC),
		},
		{
			name:      "year boundary: anchor day 20, now is Jan 5",
			now:       time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC),
			anchorDay: 20,
			wantStart: time.Date(2025, 12, 20, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 1, 19, 23, 59, 59, 0, time.UTC),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end := computeBillingCycle(tt.now, tt.anchorDay)
			assert.Equal(t, tt.wantStart, start)
			assert.Equal(t, tt.wantEnd, end)
		})
	}
}

func TestDaysInMonth(t *testing.T) {
	assert.Equal(t, 31, daysInMonth(2026, time.January))
	assert.Equal(t, 28, daysInMonth(2026, time.February))
	assert.Equal(t, 29, daysInMonth(2024, time.February))
	assert.Equal(t, 30, daysInMonth(2026, time.April))
	assert.Equal(t, 31, daysInMonth(2026, time.December))
}
