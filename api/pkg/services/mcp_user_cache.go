package services

import (
	"context"
	"hash/maphash"
	"sync"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/repositories"
	"github.com/NdoleStudio/stacktrace"
	"github.com/dgraph-io/ristretto/v2"
)

// Match the default delegation lifetime to bound stale identities on other API instances.
const mcpUserCacheTTL = 2 * time.Minute

// MCPUserCache looks up verified subjects in the shared authentication cache.
type MCPUserCache struct {
	users repositories.UserRepository
	cache *ristretto.Cache[string, entities.AuthContext]
	seed  maphash.Seed
	locks [256]sync.Mutex
}

func NewMCPUserCache(users repositories.UserRepository, cache *ristretto.Cache[string, entities.AuthContext]) *MCPUserCache {
	return &MCPUserCache{users: users, cache: cache, seed: maphash.MakeSeed()}
}

func mcpUserCacheKey(id entities.UserID) string {
	return "mcp:" + string(id)
}

// Serialize misses with deletion so an in-flight read cannot repopulate a deleted user.
func (c *MCPUserCache) lock(key string) *sync.Mutex {
	return &c.locks[maphash.String(c.seed, key)%uint64(len(c.locks))]
}

func (c *MCPUserCache) Load(ctx context.Context, id entities.UserID) (entities.AuthContext, error) {
	key := mcpUserCacheKey(id)
	if user, ok := c.cache.Get(key); ok {
		return user, nil
	}

	mu := c.lock(key)
	mu.Lock()
	defer mu.Unlock()
	if user, ok := c.cache.Get(key); ok {
		return user, nil
	}

	// Do not restart the auth TTL from a potentially stale Redis snapshot.
	user, err := c.users.LoadFresh(ctx, id)
	if err != nil {
		return entities.AuthContext{}, stacktrace.Propagate(err, "cannot load MCP user")
	}
	identity := entities.AuthContext{ID: user.ID, Email: user.Email}
	if !identity.IsNoop() && c.cache.SetWithTTL(key, identity, 1, mcpUserCacheTTL) {
		c.cache.Wait()
	}
	return identity, nil
}

func (c *MCPUserCache) invalidate(id entities.UserID) {
	key := mcpUserCacheKey(id)
	mu := c.lock(key)
	mu.Lock()
	defer mu.Unlock()
	c.cache.Del(key)
}
