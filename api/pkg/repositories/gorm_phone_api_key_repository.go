package repositories

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cockroachdb/cockroach-go/v2/crdb/crdbgorm"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/dgraph-io/ristretto/v2"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// gormPhoneAPIKeyRepository is responsible for persisting entities.PhoneAPIKey
type gormPhoneAPIKeyRepository struct {
	logger telemetry.Logger
	tracer telemetry.Tracer
	cache  *ristretto.Cache[string, entities.AuthContext]
	db     *gorm.DB
}

// NewGormPhoneAPIKeyRepository creates the GORM version of the PhoneAPIKeyRepository
func NewGormPhoneAPIKeyRepository(
	logger telemetry.Logger,
	tracer telemetry.Tracer,
	db *gorm.DB,
	cache *ristretto.Cache[string, entities.AuthContext],
) PhoneAPIKeyRepository {
	return &gormPhoneAPIKeyRepository{
		logger: logger.WithService(fmt.Sprintf("%T", &gormPhoneAPIKeyRepository{})),
		tracer: tracer,
		cache:  cache,
		db:     db,
	}
}

func (repository *gormPhoneAPIKeyRepository) RemovePhoneByID(ctx context.Context, userID entities.UserID, phoneID uuid.UUID, phoneNumber string) error {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	query := `
UPDATE phone_api_keys
SET phone_ids = array_remove(phone_ids, ?),
    phone_numbers = array_remove(phone_numbers, ?)
WHERE user_id = ? AND array_position(phone_ids, ?) IS NOT NULL;
`
	err := repository.db.WithContext(ctx).
		Exec(query, phoneID, phoneNumber, userID, phoneID).
		Error
	if err != nil {
		return repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot remove phone with ID [%s] and number [%s] for user with ID [%s] ", phoneID, phoneNumber, userID))
	}

	repository.cache.Clear()
	return nil
}

// CountByUser returns the number of phone API keys owned by a user.
func (repository *gormPhoneAPIKeyRepository) CountByUser(ctx context.Context, userID entities.UserID) (int, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	var count int64
	err := repository.db.WithContext(ctx).
		Model(&entities.PhoneAPIKey{}).
		Where("user_id = ?", userID).
		Count(&count).Error
	if err != nil {
		return 0, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot count phone API keys for user [%s]", userID))
	}

	return int(count), nil
}

// IsPhoneBoundToOtherKey checks if a phone number is bound to an entities.PhoneAPIKey of the user other than phoneAPIKeyID
func (repository *gormPhoneAPIKeyRepository) IsPhoneBoundToOtherKey(ctx context.Context, userID entities.UserID, phoneAPIKeyID uuid.UUID, phoneNumber string) (bool, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	var count int64
	err := repository.db.WithContext(ctx).
		Model(&entities.PhoneAPIKey{}).
		Where("user_id = ?", userID).
		Where("id <> ?", phoneAPIKeyID).
		Where("phone_numbers @> ?", pq.StringArray{phoneNumber}).
		Count(&count).Error
	if err != nil {
		return false, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot check if phone number [%s] is bound to a key other than [%s] for user [%s]", phoneNumber, phoneAPIKeyID, userID))
	}

	return count > 0, nil
}

// Load an entities.PhoneAPIKey based on the entities.UserID
func (repository *gormPhoneAPIKeyRepository) Load(ctx context.Context, userID entities.UserID, phoneAPIKeyID uuid.UUID) (*entities.PhoneAPIKey, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	phoneAPIKey := new(entities.PhoneAPIKey)
	err := repository.db.WithContext(ctx).Where("user_id = ?", userID).Where("id = ?", phoneAPIKeyID).First(&phoneAPIKey).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, repository.tracer.WrapErrorSpan(span, stacktrace.PropagateWithCodef(err, ErrCodeNotFound, "[%T] with ID [%s] for user with ID [%s] does not exist", phoneAPIKey, phoneAPIKeyID, userID))
	}

	if err != nil {
		return nil, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load [%T] with ID [%s] for user with ID [%s]", phoneAPIKey, phoneAPIKeyID, userID))
	}

	return phoneAPIKey, nil
}

func (repository *gormPhoneAPIKeyRepository) Create(ctx context.Context, phoneAPIKey *entities.PhoneAPIKey) error {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	if err := repository.db.WithContext(ctx).Create(phoneAPIKey).Error; err != nil {
		return repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot save phone API key with ID [%s] for user with ID [%s]", phoneAPIKey.ID, phoneAPIKey.UserID))
	}

	return nil
}

func phoneAPIKeyCacheKey(apiKey string) string {
	return "phone-key:" + apiKey
}

func (repository *gormPhoneAPIKeyRepository) LoadAuthContext(ctx context.Context, apiKey string) (entities.AuthContext, error) {
	ctx, span, ctxLogger := repository.tracer.StartWithLogger(ctx, repository.logger)
	defer span.End()

	key := phoneAPIKeyCacheKey(apiKey)
	if authContext, found := repository.cache.Get(key); found {
		return authContext, nil
	}

	phoneAPIKey := new(entities.PhoneAPIKey)
	err := repository.db.WithContext(ctx).Where("api_key = ?", apiKey).First(phoneAPIKey).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return entities.AuthContext{}, repository.tracer.WrapErrorSpan(span, stacktrace.PropagateWithCodef(err, ErrCodeNotFound, "phone api key [%s] does not exist", apiKey))
	}

	if err != nil {
		return entities.AuthContext{}, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot load phone api key [%s]", apiKey))
	}

	authUser := entities.AuthContext{
		ID:            phoneAPIKey.UserID,
		Email:         phoneAPIKey.UserEmail,
		PhoneAPIKeyID: &phoneAPIKey.ID,
		PhoneNumbers:  phoneAPIKey.PhoneNumbers,
	}

	if result := repository.cache.SetWithTTL(key, authUser, 1, 15*time.Second); !result {
		ctxLogger.Error(repository.tracer.WrapErrorSpan(span, stacktrace.NewErrorf("cannot cache [%T] with ID [%s] and result [%t]", authUser, phoneAPIKey.ID, result)))
	}

	return authUser, nil
}

func (repository *gormPhoneAPIKeyRepository) Index(ctx context.Context, userID entities.UserID, params IndexParams) ([]*entities.PhoneAPIKey, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	query := repository.db.WithContext(ctx).Where("user_id = ?", userID)
	if len(params.Query) > 0 {
		queryPattern := "%" + params.Query + "%"
		query.Where("name ILIKE ?", queryPattern)
	}

	phoneAPIKeys := new([]*entities.PhoneAPIKey)
	if err := query.Order("created_at DESC").Limit(params.Limit).Offset(params.Skip).Find(phoneAPIKeys).Error; err != nil {
		return nil, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot fetch phone API Keys with userID [%s] and params [%+#v]", userID, params))
	}

	return *phoneAPIKeys, nil
}

func (repository *gormPhoneAPIKeyRepository) Delete(ctx context.Context, phoneAPIKey *entities.PhoneAPIKey) error {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	err := repository.db.WithContext(ctx).Delete(phoneAPIKey).Error
	if err != nil {
		return repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot delete phone API key with ID [%s] and userID [%s]", phoneAPIKey.ID, phoneAPIKey.UserID))
	}
	repository.cache.Del(phoneAPIKeyCacheKey(phoneAPIKey.APIKey))

	return nil
}

func (repository *gormPhoneAPIKeyRepository) AddPhone(ctx context.Context, phoneAPIKey *entities.PhoneAPIKey, phone *entities.Phone) (bool, error) {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	var added bool
	err := crdbgorm.ExecuteTx(ctx, repository.db, nil, func(tx *gorm.DB) error {
		// Locking every key of the user stops concurrent events from binding the phone to two keys.
		var userKeys []*entities.PhoneAPIKey
		err := tx.WithContext(ctx).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("user_id = ?", phone.UserID).
			Find(&userKeys).
			Error
		if err != nil {
			return stacktrace.Propagatef(err, "cannot lock phone API keys for user with ID [%s]", phone.UserID)
		}

		added = !slices.ContainsFunc(userKeys, func(key *entities.PhoneAPIKey) bool {
			return key.ID != phoneAPIKey.ID && slices.Contains(key.PhoneNumbers, phone.PhoneNumber)
		})
		if !added {
			return nil
		}

		query := `
UPDATE phone_api_keys
SET phone_ids = array_append(array_remove(phone_ids, ?), ?),
    phone_numbers = array_append(array_remove(phone_numbers, ?), ?)
WHERE id = ?;
`
		return tx.WithContext(ctx).
			Exec(query, phone.ID, phone.ID, phone.PhoneNumber, phone.PhoneNumber, phoneAPIKey.ID).
			Error
	})
	if err != nil {
		return false, repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot add [%T] with ID [%s] to API Key with ID [%s] for user with ID [%s]", phone, phone.ID, phoneAPIKey.ID, phone.UserID))
	}

	repository.cache.Clear()
	return added, nil
}

func (repository *gormPhoneAPIKeyRepository) RemovePhone(ctx context.Context, phoneAPIKey *entities.PhoneAPIKey, phone *entities.Phone) error {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	query := `
UPDATE phone_api_keys
SET phone_ids = array_remove(phone_ids, ?),
    phone_numbers = array_remove(phone_numbers, ?)
WHERE id = ?;
`
	err := repository.db.WithContext(ctx).
		Exec(query, phone.ID, phone.PhoneNumber, phoneAPIKey.ID).
		Error
	if err != nil {
		return repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot remove phone with ID [%s] from phone API key with ID [%s]", phone.ID, phoneAPIKey.ID))
	}

	repository.cache.Clear()
	return nil
}

func (repository *gormPhoneAPIKeyRepository) DeleteAllForUser(ctx context.Context, userID entities.UserID) error {
	ctx, span := repository.tracer.Start(ctx)
	defer span.End()

	if err := repository.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&entities.PhoneAPIKey{}).Error; err != nil {
		return repository.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot delete all [%T] for user with ID [%s]", &entities.PhoneAPIKey{}, userID))
	}

	return nil
}
