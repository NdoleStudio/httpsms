package services

import (
	"context"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/emails"
	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/google/uuid"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type usageAlertMailer struct {
	messages []*emails.Email
}

func (m *usageAlertMailer) Send(_ context.Context, message *emails.Email) error {
	m.messages = append(m.messages, message)
	return nil
}

func TestBillingServiceMessageQueries(t *testing.T) {
	db, err := gorm.Open(gormlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.BillingUsage{}))
	logger := &testLogger{}
	tracer := telemetry.NewOtelLogger("test", logger)
	mailer := &usageAlertMailer{}
	service := NewBillingService(logger, tracer, nil, mailer,
		emails.NewHermesUserEmailFactory(&emails.HermesGeneratorConfig{AppName: "httpSMS", AppURL: "https://httpsms.com"}),
		repositories.NewGormBillingUsageRepository(logger, tracer, db),
		repositories.NewGormUserRepository(logger, tracer, nil, db, nil))

	user := entities.User{ID: "owner", Email: "owner@example.com", SubscriptionName: entities.SubscriptionNameFree}
	require.NoError(t, db.Create(&user).Error)
	now := time.Now().UTC().Truncate(time.Second)
	past := now.AddDate(0, -1, 0)
	for _, timestamp := range []time.Time{now, past} {
		require.NoError(t, db.Create(&entities.BillingUsage{
			ID: uuid.New(), UserID: user.ID, SentMessages: 100, ReceivedMessages: 58,
			StartTimestamp: timestamp.Add(-time.Hour), EndTimestamp: timestamp.Add(time.Hour),
		}).Error)
	}

	var statements []string
	require.NoError(t, db.Callback().Update().After("gorm:update").Register("count_updates", func(tx *gorm.DB) {
		statements = append(statements, "update "+tx.Statement.Table)
	}))
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("count_reads", func(tx *gorm.DB) {
		statements = append(statements, "read "+tx.Statement.Table)
	}))

	require.NoError(t, service.RegisterSentMessage(t.Context(), uuid.New(), now, user.ID))
	require.Equal(t, []string{"update billing_usages"}, statements)
	require.Empty(t, mailer.messages)

	statements = nil
	require.NoError(t, service.RegisterReceivedMessage(t.Context(), uuid.New(), now, user.ID))
	require.Equal(t, []string{"update billing_usages", "read users"}, statements)
	require.Len(t, mailer.messages, 1)
	require.Contains(t, mailer.messages[0].Subject, "80%")
	require.Contains(t, mailer.messages[0].HTML, "sent 101 messages and received 59")

	// Late messages must neither repeat the current alert nor send an expired one.
	statements = nil
	require.NoError(t, service.RegisterReceivedMessage(t.Context(), uuid.New(), past, user.ID))
	require.NoError(t, service.RegisterSentMessage(t.Context(), uuid.New(), past, user.ID))
	require.Equal(t, []string{"update billing_usages", "update billing_usages"}, statements)
	require.Len(t, mailer.messages, 1)

	// A different plan's threshold is a candidate, not a reason to send.
	require.NoError(t, db.Model(&user).Update("subscription_name", entities.SubscriptionName5KYearly).Error)
	window := db.Model(&entities.BillingUsage{}).Where("user_id = ? AND end_timestamp > ?", user.ID, now)
	require.NoError(t, window.UpdateColumn("sent_messages", 120).Error)
	require.NoError(t, service.RegisterSentMessage(t.Context(), uuid.New(), now, user.ID))
	require.Len(t, mailer.messages, 1)

	require.NoError(t, window.UpdateColumn("sent_messages", 3940).Error)
	statements = nil
	require.NoError(t, service.RegisterSentMessage(t.Context(), uuid.New(), now, user.ID))
	require.Equal(t, []string{"update billing_usages", "read users"}, statements)
	require.Len(t, mailer.messages, 2)
	require.Contains(t, mailer.messages[1].Subject, "80%")
}
