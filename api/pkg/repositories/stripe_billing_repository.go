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
	db     *gorm.DB
	tracer telemetry.Tracer
	logger telemetry.Logger
}

func NewStripeBillingRepository(logger telemetry.Logger, tracer telemetry.Tracer, db *gorm.DB) *StripeBillingRepository {
	return &StripeBillingRepository{db: db, tracer: tracer, logger: logger.WithService("StripeBillingRepository")}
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

type StripeUpdate func(*entities.User, *entities.StripeBilling) error

const ErrCodeStripeSettlementPending = stacktrace.ErrorCode(1001)

func (r *StripeBillingRepository) Update(ctx context.Context, id entities.UserID, eventID string, update StripeUpdate) error {
	return r.withUser(ctx, id, eventID, false, update)
}

func (r *StripeBillingRepository) Delete(ctx context.Context, id entities.UserID, check StripeUpdate) error {
	return r.withUser(ctx, id, "", true, check)
}

// Lock the existing user, not the optional billing row: first checkout, deletion
// and provider changes must serialize even before a customer exists.
func (r *StripeBillingRepository) withUser(ctx context.Context, id entities.UserID, eventID string, deleting bool, update StripeUpdate) error {
	ctx, span, _ := r.tracer.StartWithLogger(ctx, r.logger)
	defer span.End()
	var retryErr error
	err := crdbgorm.ExecuteTx(ctx, r.db, nil, func(tx *gorm.DB) error {
		retryErr = nil
		var user entities.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&user).Error; err != nil {
			return stacktrace.Propagatef(err, "cannot lock account")
		}
		if eventID != "" {
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&entities.StripeEvent{ID: eventID})
			if result.Error != nil {
				return stacktrace.Propagatef(result.Error, "cannot record Stripe event")
			}
			if result.RowsAffected == 0 {
				return nil
			}
		}
		state := entities.StripeBilling{UserID: id}
		if err := tx.Limit(1).Find(&state).Error; err != nil {
			return stacktrace.Propagatef(err, "cannot load Stripe state")
		}
		before, previous := user, state
		if err := update(&user, &state); err != nil {
			if eventID == "" || stacktrace.GetCode(err) != ErrCodeStripeSettlementPending {
				return stacktrace.Propagatef(err, "billing operation failed")
			}
			// A confirmed cancellation must commit even if settlement lookup
			// failed. Leave this delivery unacknowledged for Stripe's retry.
			retryErr = err
			if err := tx.Delete(&entities.StripeEvent{ID: eventID}).Error; err != nil {
				return stacktrace.Propagatef(err, "cannot release Stripe event for retry")
			}
		}
		if deleting {
			if err := tx.Delete(&state).Error; err != nil {
				return stacktrace.Propagatef(err, "cannot delete Stripe state")
			}
			if err := tx.Delete(&user).Error; err != nil {
				return stacktrace.Propagatef(err, "cannot delete account")
			}
			return nil
		}
		if state != previous {
			if err := tx.Save(&state).Error; err != nil {
				return stacktrace.Propagatef(err, "cannot save Stripe state")
			}
		}
		if user != before {
			if err := tx.Save(&user).Error; err != nil {
				return stacktrace.Propagatef(err, "cannot save account")
			}
		}
		return nil
	})
	if err != nil {
		return r.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot commit billing operation for user [%s]", id))
	}
	if retryErr != nil {
		return r.tracer.WrapErrorSpan(span, retryErr)
	}
	return nil
}
