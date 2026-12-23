package repositories

import (
	"context"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/cockroachdb/cockroach-go/v2/crdb/crdbgorm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type StripeBillingRepository struct {
	db          *gorm.DB
	tracer      telemetry.Tracer
	logger      telemetry.Logger
	lookupCache *UserLookupCache
}

func NewStripeBillingRepository(logger telemetry.Logger, tracer telemetry.Tracer, db *gorm.DB, lookupCache *UserLookupCache) *StripeBillingRepository {
	return &StripeBillingRepository{db: db, tracer: tracer, logger: logger.WithService("StripeBillingRepository"), lookupCache: lookupCache}
}

func (r *StripeBillingRepository) UserID(ctx context.Context, customerID string) (entities.UserID, error) {
	ctx, span := r.tracer.Start(ctx)
	defer span.End()
	var state entities.StripeBilling
	if err := r.db.WithContext(ctx).Where("customer_id = ?", customerID).Limit(1).Find(&state).Error; err != nil {
		return "", r.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot look up Stripe customer"))
	}
	return state.UserID, nil
}

// Processed reports whether an event was already recorded.
func (r *StripeBillingRepository) Processed(ctx context.Context, eventID string) (bool, error) {
	ctx, span := r.tracer.Start(ctx)
	defer span.End()
	var event entities.StripeEvent
	result := r.db.WithContext(ctx).Where("id = ?", eventID).Limit(1).Find(&event)
	if result.Error != nil {
		return false, r.tracer.WrapErrorSpan(span, stacktrace.Propagatef(result.Error, "cannot look up billing event [%s]", eventID))
	}
	return result.RowsAffected > 0, nil
}

type StripeUpdate func(*entities.User, *entities.StripeBilling) error

const ErrCodeStripeSettlementPending = stacktrace.ErrorCode(1001)

func (r *StripeBillingRepository) Update(ctx context.Context, id entities.UserID, eventID string, update StripeUpdate) error {
	return r.withUser(ctx, id, eventID, false, update)
}

func (r *StripeBillingRepository) Delete(ctx context.Context, id entities.UserID, check StripeUpdate) error {
	return r.withUser(ctx, id, "", true, check)
}

func (r *StripeBillingRepository) withUser(ctx context.Context, id entities.UserID, eventID string, deleting bool, update StripeUpdate) error {
	ctx, span, _ := r.tracer.StartWithLogger(ctx, r.logger)
	defer span.End()
	var retryErr error
	var userChanged bool
	err := crdbgorm.ExecuteTx(ctx, r.db, nil, func(tx *gorm.DB) error {
		retryErr = nil
		userChanged = false
		account, err := r.lockAccountForEvent(tx, id, eventID)
		if err != nil || account == nil {
			return err
		}
		before := *account
		retryErr, err = account.apply(tx, eventID, update)
		if err != nil {
			return err
		}
		if deleting {
			if err := account.delete(tx); err != nil {
				return err
			}
			userChanged = true
			return nil
		}
		if err := account.saveChanges(tx, &before); err != nil {
			return err
		}
		userChanged = account.user != before.user
		return nil
	})
	if err != nil {
		return r.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot commit billing operation for user [%s]", id))
	}
	if userChanged {
		r.lookupCache.Invalidate(ctx, id)
	}
	if retryErr != nil {
		return r.tracer.WrapErrorSpan(span, retryErr)
	}
	return nil
}

type stripeBillingAccount struct {
	user  entities.User
	state entities.StripeBilling
}

func (account *stripeBillingAccount) apply(tx *gorm.DB, eventID string, update StripeUpdate) (retryAfterCommit, rollback error) {
	err := update(&account.user, &account.state)
	if err == nil {
		return nil, nil
	}
	if eventID == "" || stacktrace.GetCode(err) != ErrCodeStripeSettlementPending {
		return nil, stacktrace.Propagatef(err, "billing operation failed")
	}
	// Commit the cancellation, but leave this delivery unacknowledged so
	// Stripe can retry the failed settlement lookup.
	if releaseErr := tx.Delete(&entities.StripeEvent{ID: eventID}).Error; releaseErr != nil {
		return nil, stacktrace.Propagatef(releaseErr, "cannot release Stripe event for retry")
	}
	return err, nil
}

// Lock the existing user, not the optional billing row: first checkout, deletion
// and provider changes must serialize even before a customer exists.
func (r *StripeBillingRepository) lockAccountForEvent(tx *gorm.DB, id entities.UserID, eventID string) (*stripeBillingAccount, error) {
	var account stripeBillingAccount
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&account.user).Error; err != nil {
		return nil, stacktrace.Propagatef(err, "cannot lock account")
	}
	if eventID != "" {
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entities.StripeEvent{ID: eventID})
		if result.Error != nil {
			return nil, stacktrace.Propagatef(result.Error, "cannot record Stripe event")
		}
		if result.RowsAffected == 0 {
			return nil, nil // Already processed.
		}
	}
	account.state.UserID = id
	if err := tx.Limit(1).Find(&account.state).Error; err != nil {
		return nil, stacktrace.Propagatef(err, "cannot load Stripe state")
	}
	return &account, nil
}

func (account *stripeBillingAccount) delete(tx *gorm.DB) error {
	if err := tx.Delete(&account.state).Error; err != nil {
		return stacktrace.Propagatef(err, "cannot delete Stripe state")
	}
	if err := tx.Delete(&account.user).Error; err != nil {
		return stacktrace.Propagatef(err, "cannot delete account")
	}
	return nil
}

func (account *stripeBillingAccount) saveChanges(tx *gorm.DB, before *stripeBillingAccount) error {
	if account.state != before.state {
		if err := tx.Save(&account.state).Error; err != nil {
			return stacktrace.Propagatef(err, "cannot save Stripe state")
		}
	}
	if account.user != before.user {
		if err := tx.Save(&account.user).Error; err != nil {
			return stacktrace.Propagatef(err, "cannot save account")
		}
	}
	return nil
}
