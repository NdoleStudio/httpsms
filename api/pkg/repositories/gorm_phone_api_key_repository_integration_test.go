//go:build integration

package repositories

import (
	"context"
	"os"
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

func TestPhoneAPIKeyRepositoryPhoneBinding(t *testing.T) {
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
	owner, other := createKey(), createKey()
	phone := &entities.Phone{ID: uuid.New(), UserID: userID, PhoneNumber: "+18005550199"}
	requireBoundToOtherKey := func(key *entities.PhoneAPIKey, want bool) {
		t.Helper()
		bound, err := repository.IsPhoneBoundToOtherKey(t.Context(), userID, key.ID, phone.PhoneNumber)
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
	_, cached := cache.Get(owner.APIKey)
	require.True(t, cached)

	require.NoError(t, repository.RemovePhone(t.Context(), owner, phone))
	requireBoundToOtherKey(other, false)
	authUser, err = repository.LoadAuthContext(t.Context(), owner.APIKey)
	require.NoError(t, err)
	require.Empty(t, authUser.PhoneNumbers)
}
