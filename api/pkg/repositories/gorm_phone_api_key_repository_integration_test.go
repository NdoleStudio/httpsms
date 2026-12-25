//go:build integration

package repositories

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/dgraph-io/ristretto/v2"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func newPhoneAPIKeyTestRepository(t *testing.T) (PhoneAPIKeyRepository, *ristretto.Cache[string, entities.AuthContext], func() *entities.PhoneAPIKey) {
	t.Helper()
	dsn := os.Getenv("TEST_HEARTBEAT_SQL_DSN")
	require.NotEmpty(t, dsn)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	cache, err := ristretto.NewCache(&ristretto.Config[string, entities.AuthContext]{NumCounters: 100, MaxCost: 1000, BufferItems: 64})
	require.NoError(t, err)
	t.Cleanup(cache.Close)

	logger := &messageThreadTestLogger{}
	repository := NewGormPhoneAPIKeyRepository(logger, telemetry.NewOtelLogger("test", logger), db, cache)
	userID := entities.UserID(uuid.NewString())
	t.Cleanup(func() { require.NoError(t, repository.DeleteAllForUser(context.Background(), userID)) })
	createKey := func() *entities.PhoneAPIKey {
		key := &entities.PhoneAPIKey{ID: uuid.New(), UserID: userID, UserEmail: "user@example.com", PhoneNumbers: pq.StringArray{}, PhoneIDs: pq.StringArray{}, APIKey: "pk_" + uuid.NewString()}
		require.NoError(t, repository.Create(t.Context(), key))
		return key
	}
	return repository, cache, createKey
}

func TestPhoneAPIKeyRepositoryPhoneBinding(t *testing.T) {
	repository, cache, createKey := newPhoneAPIKeyTestRepository(t)
	owner, other := createKey(), createKey()
	phone := &entities.Phone{ID: uuid.New(), UserID: owner.UserID, PhoneNumber: "+18005550199"}
	requireBoundToOtherKey := func(key *entities.PhoneAPIKey, want bool) {
		t.Helper()
		bound, err := repository.IsPhoneBoundToOtherKey(t.Context(), key.UserID, key.ID, phone.PhoneNumber)
		require.NoError(t, err)
		require.Equal(t, want, bound)
	}

	requireAddPhone := func(key *entities.PhoneAPIKey, want bool) {
		t.Helper()
		added, err := repository.AddPhone(t.Context(), key, phone)
		require.NoError(t, err)
		require.Equal(t, want, added)
	}

	requireBoundToOtherKey(other, false)

	requireAddPhone(owner, true)
	requireAddPhone(owner, true)
	requireBoundToOtherKey(owner, false)
	requireBoundToOtherKey(other, true)

	requireAddPhone(other, false)
	requireBoundToOtherKey(owner, false)
	requireBoundToOtherKey(other, true)

	authUser, err := repository.LoadAuthContext(t.Context(), owner.APIKey)
	require.NoError(t, err)
	require.Equal(t, []string{phone.PhoneNumber}, authUser.PhoneNumbers)
	cache.Wait()
	_, cached := cache.Get(phoneAPIKeyCacheKey(owner.APIKey))
	require.True(t, cached)

	require.NoError(t, repository.RemovePhone(t.Context(), owner, phone))
	requireBoundToOtherKey(other, false)
	authUser, err = repository.LoadAuthContext(t.Context(), owner.APIKey)
	require.NoError(t, err)
	require.Empty(t, authUser.PhoneNumbers)
}

func TestPhoneAPIKeyRepositoryRestoresReplacedPhoneAfterLateDelete(t *testing.T) {
	repository, _, createKey := newPhoneAPIKeyTestRepository(t)
	key := createKey()
	deleted := &entities.Phone{ID: uuid.New(), UserID: key.UserID, PhoneNumber: "+18005550199"}
	replacement := &entities.Phone{ID: uuid.New(), UserID: key.UserID, PhoneNumber: deleted.PhoneNumber}
	addPhone := func(phone *entities.Phone) {
		t.Helper()
		added, err := repository.AddPhone(t.Context(), key, phone)
		require.NoError(t, err)
		require.True(t, added)
	}

	addPhone(deleted)
	addPhone(replacement)
	require.NoError(t, repository.RemovePhoneByID(t.Context(), key.UserID, deleted.ID, deleted.PhoneNumber))
	addPhone(replacement)

	stored, err := repository.Load(t.Context(), key.UserID, key.ID)
	require.NoError(t, err)
	require.Equal(t, pq.StringArray{replacement.ID.String()}, stored.PhoneIDs)
	require.Equal(t, pq.StringArray{replacement.PhoneNumber}, stored.PhoneNumbers)
}

func TestPhoneAPIKeyRepositoryBindsPhoneToOneKeyConcurrently(t *testing.T) {
	repository, _, createKey := newPhoneAPIKeyTestRepository(t)
	keys := []*entities.PhoneAPIKey{createKey(), createKey()}

	for round := range 20 {
		phone := &entities.Phone{ID: uuid.New(), UserID: keys[0].UserID, PhoneNumber: fmt.Sprintf("+180055501%02d", round)}
		added := make([]bool, len(keys))
		errs := make([]error, len(keys))
		start := make(chan struct{})
		var group sync.WaitGroup
		for i, key := range keys {
			group.Go(func() {
				<-start
				added[i], errs[i] = repository.AddPhone(t.Context(), key, phone)
			})
		}
		close(start)
		group.Wait()

		require.NoError(t, errors.Join(errs...))
		require.NotEqual(t, added[0], added[1])
		for i, key := range keys {
			stored, err := repository.Load(t.Context(), key.UserID, key.ID)
			require.NoError(t, err)
			require.Equal(t, added[i], slices.Contains(stored.PhoneNumbers, phone.PhoneNumber))
		}
	}
}
