package services

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mcpUserRepository struct {
	repositories.UserRepository
	reads atomic.Int32
}

func (repo *mcpUserRepository) LoadFresh(_ context.Context, id entities.UserID) (*entities.User, error) {
	if repo.reads.Add(1) > 1 {
		return nil, assert.AnError
	}
	return &entities.User{ID: id, Email: "owner@example.com"}, nil
}

func newTestMCPUserCache(t *testing.T, users repositories.UserRepository) *MCPUserCache {
	t.Helper()
	cache, err := ristretto.NewCache(&ristretto.Config[string, entities.AuthContext]{
		NumCounters: 10000, MaxCost: 1000, BufferItems: 64,
	})
	require.NoError(t, err)
	t.Cleanup(cache.Close)
	return NewMCPUserCache(users, cache)
}

func TestMCPUserCacheCoalescesReadsWithoutExtendingExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &mcpUserRepository{}
		cache := newTestMCPUserCache(t, repo)

		var requests sync.WaitGroup
		for range 10 {
			requests.Go(func() {
				user, err := cache.Load(t.Context(), "owner")
				assert.NoError(t, err)
				assert.Equal(t, entities.UserID("owner"), user.ID)
			})
		}
		requests.Wait()
		time.Sleep(119 * time.Second)
		_, err := cache.Load(t.Context(), "owner")
		require.NoError(t, err)
		require.EqualValues(t, 1, repo.reads.Load())

		time.Sleep(2 * time.Second)
		_, err = cache.Load(t.Context(), "owner")
		require.Error(t, err)
		require.EqualValues(t, 2, repo.reads.Load())
	})
}
