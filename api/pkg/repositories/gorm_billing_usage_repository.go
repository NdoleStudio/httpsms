package repositories

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/cockroachdb/cockroach-go/v2/crdb"
	"github.com/cockroachdb/cockroach-go/v2/crdb/crdbgorm"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// gormBillingUsageRepository is responsible for persisting entities.BillingUsage
type gormBillingUsageRepository struct {
	logger telemetry.Logger
	tracer telemetry.Tracer
	db     *gorm.DB
}

// NewGormBillingUsageRepository creates the GORM version of the BillingUsageRepository
func NewGormBillingUsageRepository(
	logger telemetry.Logger,
	tracer telemetry.Tracer,
	db *gorm.DB,
) BillingUsageRepository {
	return &gormBillingUsageRepository{
		logger: logger.WithService(fmt.Sprintf("%T", &gormBillingUsageRepository{})),
		tracer: tracer,
		db:     db,
	}
}

// DeleteForUser deletes all billing usages for a user
func (repository *gormBillingUsageRepository) DeleteAllForUser(ctx context.Context, userID entities.UserID) error {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	if err := repository.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&entities.BillingUsage{}).Error; err != nil {
		return repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot delete all [%T] for user with ID [%s]", &entities.BillingUsage{}, userID))
	}

	return nil
}

// RegisterSentMessage registers a message as sent
func (repository *gormBillingUsageRepository) RegisterSentMessage(ctx context.Context, timestamp time.Time, userID entities.UserID) (*entities.BillingUsage, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	return repository.increment(ctx, timestamp, userID, "sent_messages", &entities.BillingUsage{SentMessages: 1})
}

// RegisterReceivedMessage registers a message as received
func (repository *gormBillingUsageRepository) RegisterReceivedMessage(ctx context.Context, timestamp time.Time, userID entities.UserID) (*entities.BillingUsage, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	return repository.increment(ctx, timestamp, userID, "received_messages", &entities.BillingUsage{ReceivedMessages: 1})
}

func (repository *gormBillingUsageRepository) increment(ctx context.Context, timestamp time.Time, userID entities.UserID, column string, usage *entities.BillingUsage) (*entities.BillingUsage, error) {
	usage.UserID = userID
	err := repository.withBillingUsage(ctx, timestamp, userID, usage, func(query *gorm.DB) *gorm.DB {
		return query.Clauses(clause.Returning{Columns: []clause.Column{
			{Name: "sent_messages"},
			{Name: "received_messages"},
			{Name: "start_timestamp"},
			{Name: "end_timestamp"},
		}}).UpdateColumn(column, gorm.Expr("? + ?", clause.Column{Name: column}, 1))
	})
	if err != nil {
		return nil, stacktrace.Propagatef(err, "cannot increment billing usage for user [%s]", userID)
	}
	return usage, nil
}

// GetCurrent returns the current billing usage by entities.UserID
func (repository *gormBillingUsageRepository) GetCurrent(ctx context.Context, userID entities.UserID) (*entities.BillingUsage, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	var usage entities.BillingUsage
	err := repository.withBillingUsage(ctx, time.Now(), userID, &usage, func(query *gorm.DB) *gorm.DB {
		return query.Order("id").Limit(1).Find(&usage)
	})
	if err != nil {
		return &usage, stacktrace.Propagatef(err, "cannot load billing usage for user [%s]", userID)
	}

	return &usage, nil
}

// GetHistory returns past billing usage by entities.UserID
func (repository *gormBillingUsageRepository) GetHistory(ctx context.Context, userID entities.UserID, params IndexParams) (*[]entities.BillingUsage, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	timestamp := time.Now().UTC().Truncate(time.Second)
	usages := new([]entities.BillingUsage)

	err := repository.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Where("end_timestamp < ?", timestamp).
		Order("start_timestamp DESC").
		Limit(params.Limit).
		Offset(params.Skip).
		Find(&usages).
		Error
	if err != nil {
		return nil, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot fetch billing usage history for userID [%s] and params [%+#v]", userID, params))
	}

	return usages, nil
}

// withBillingUsage applies existing to a matching window or inserts usage on a miss.
func (repository *gormBillingUsageRepository) withBillingUsage(
	ctx context.Context,
	timestamp time.Time,
	userID entities.UserID,
	usage *entities.BillingUsage,
	existing func(*gorm.DB) *gorm.DB,
) error {
	timestamp = timestamp.UTC().Truncate(time.Second)
	initial := *usage
	apply := func(db *gorm.DB) *gorm.DB {
		*usage = initial // Discard IDs and counters from any prior transaction attempt.
		return existing(db.Model(usage).
			Where("user_id = ?", userID).
			Where("start_timestamp <= ?", timestamp).
			Where("end_timestamp >= ?", timestamp))
	}

	// The matching window is read or incremented atomically in one statement.
	var matched bool
	err := crdb.ExecuteCtx(ctx, func(ctx context.Context, _ ...any) error {
		result := apply(repository.db.Session(&gorm.Session{Context: ctx, SkipDefaultTransaction: true}))
		matched = result.RowsAffected > 0
		return result.Error
	})
	if err != nil || matched {
		return err
	}

	return crdbgorm.ExecuteTx(ctx, repository.db, nil, func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		// Only creators need to serialize with anchor changes. Another creator
		// may have filled the gap while we waited for the same user lock.
		var user entities.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", userID).First(&user).Error; err != nil {
			return stacktrace.Propagatef(err, "cannot lock user [%s] to compute billing cycle", userID)
		}
		if result := apply(tx); result.Error != nil || result.RowsAffected > 0 {
			return result.Error
		}
		return repository.createBillingUsageForUser(tx, &user, timestamp, usage)
	})
}

func (repository *gormBillingUsageRepository) billingAnchorDay(tx *gorm.DB, user *entities.User) (int, error) {
	anchor := user.GetBillingAnchorDay()
	if user.IsOnFreePlan() || user.SubscriptionID == nil || !strings.HasPrefix(*user.SubscriptionID, "sub_") {
		return anchor, nil
	}

	var state entities.StripeBilling
	if err := tx.Select("billing_anchor_day").
		Where("user_id = ? AND subscription_id = ?", user.ID, *user.SubscriptionID).
		Find(&state).Error; err != nil {
		return 0, stacktrace.Propagatef(err, "cannot load Stripe billing anchor for user [%s]", user.ID)
	}
	if state.BillingAnchorDay >= 1 && state.BillingAnchorDay <= 31 {
		return state.BillingAnchorDay, nil
	}
	return anchor, nil
}

func (repository *gormBillingUsageRepository) createBillingUsageForUser(tx *gorm.DB, user *entities.User, timestamp time.Time, usage *entities.BillingUsage) error {
	anchor, err := repository.billingAnchorDay(tx, user)
	if err != nil {
		return err
	}

	// A changed renewal day can put the new monthly window across an existing
	// one. Look both ways because delayed messages can create older windows.
	start, end := computeBillingCycle(timestamp, anchor)
	var nearby []entities.BillingUsage
	if err := tx.Select("start_timestamp", "end_timestamp").
		Where("user_id = ?", user.ID).
		Where("end_timestamp >= ?", start).
		Where("start_timestamp <= ?", end).
		Find(&nearby).Error; err != nil {
		return stacktrace.Propagatef(err, "cannot load adjacent billing cycles for user [%s]", user.ID)
	}

	// Clip just the transition window; subsequent cycles use the new renewal day.
	for _, row := range nearby {
		if row.EndTimestamp.Before(timestamp) && !row.EndTimestamp.Before(start) {
			start = row.EndTimestamp.UTC().Add(time.Second)
		}
		if row.StartTimestamp.After(timestamp) && !row.StartTimestamp.After(end) {
			end = row.StartTimestamp.UTC().Add(-time.Second)
		}
	}

	usage.ID = uuid.New()
	usage.UserID = user.ID
	usage.StartTimestamp = start
	usage.EndTimestamp = end
	if err := tx.Create(usage).Error; err != nil {
		return stacktrace.Propagatef(err, "cannot create billing usage for user [%s]", user.ID)
	}
	return nil
}

// computeBillingCycle returns the start and end timestamps of the billing cycle
// that contains `now`, given the user's anchor day (1–31). The anchor day is
// dynamically clamped to the number of days in the relevant month.
func computeBillingCycle(now time.Time, anchorDay int) (start, end time.Time) {
	clampedDay := min(anchorDay, daysInMonth(now.Year(), now.Month()))

	if now.Day() >= clampedDay {
		start = time.Date(now.Year(), now.Month(), clampedDay, 0, 0, 0, 0, time.UTC)
	} else {
		prev := time.Date(now.Year(), now.Month(), 0, 0, 0, 0, 0, time.UTC)
		prevClamped := min(anchorDay, daysInMonth(prev.Year(), prev.Month()))
		start = time.Date(prev.Year(), prev.Month(), prevClamped, 0, 0, 0, 0, time.UTC)
	}

	nextMonth := start.Month() + 1
	nextYear := start.Year()
	if nextMonth > 12 {
		nextMonth = 1
		nextYear++
	}

	nextClamped := min(anchorDay, daysInMonth(nextYear, nextMonth))
	nextCycleStart := time.Date(nextYear, nextMonth, nextClamped, 0, 0, 0, 0, time.UTC)

	end = nextCycleStart.Add(-time.Second)

	return start, end
}

// daysInMonth returns the number of days in the given month/year.
func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
