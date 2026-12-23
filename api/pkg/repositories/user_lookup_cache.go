package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/cache"
	"github.com/NdoleStudio/httpsms/pkg/entities"
	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/singleflight"
)

const (
	userLookupCacheTTL    = time.Minute
	userLookupRedisBudget = 200 * time.Millisecond
	userLookupLoadBudget  = 5 * time.Second
)

var finishUserLookup = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
if ARGV[2] == "" then
	return redis.call("DEL", KEYS[1])
end
redis.call("PSETEX", KEYS[1], ARGV[3], ARGV[2])
return 1
`)

// UserLookupCache shares read-only user snapshots between API instances.
type UserLookupCache struct {
	*cache.RedisCache
	logger telemetry.Logger
	loads  singleflight.Group
}

// NewUserLookupCache creates a cache using a dedicated, deadline-aware Redis client.
func NewUserLookupCache(logger telemetry.Logger, tracer telemetry.Tracer, client *redis.Client, duration metric.Float64Histogram) *UserLookupCache {
	return &UserLookupCache{
		RedisCache: cache.NewRedisCache(tracer, client, duration, "user_lookup"),
		logger:     logger.WithService(fmt.Sprintf("%T", &UserLookupCache{})),
	}
}

func userLookupCacheKey(id entities.UserID) string {
	return "user-lookup:v1:" + string(id)
}

// Load returns an independent snapshot, falling back to SQL on cache failures.
func (c *UserLookupCache) Load(ctx context.Context, id entities.UserID, load func(context.Context, entities.UserID) (*entities.User, error)) (*entities.User, error) {
	if c == nil {
		return load(ctx, id)
	}
	if err := ctx.Err(); err != nil {
		return nil, stacktrace.Propagatef(err, "cannot wait for cached user [%s]", id)
	}
	// Fiber request strings can reference buffers reused by the next request.
	id = entities.UserID(strings.Clone(string(id)))
	results := c.loads.DoChan(userLookupCacheKey(id), func() (any, error) {
		sharedCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), userLookupLoadBudget)
		defer cancel()
		return c.load(sharedCtx, id, load)
	})
	select {
	case <-ctx.Done():
		return nil, stacktrace.Propagatef(ctx.Err(), "cannot wait for cached user [%s]", id)
	case result := <-results:
		if err := ctx.Err(); err != nil {
			return nil, stacktrace.Propagatef(err, "cannot wait for cached user [%s]", id)
		}
		if result.Err != nil {
			return nil, result.Err
		}
		return cloneUserLookup(result.Val.(*entities.User)), nil
	}
}

func (c *UserLookupCache) load(ctx context.Context, id entities.UserID, load func(context.Context, entities.UserID) (*entities.User, error)) (*entities.User, error) {
	key := userLookupCacheKey(id)
	cacheCtx, cancelCache := context.WithTimeout(ctx, userLookupRedisBudget)
	defer cancelCache()
	var user entities.User
	_, outcome, err := c.Lookup(cacheCtx, key, func(cached string) cache.LookupResult {
		if strings.HasPrefix(cached, "loading:") {
			return cache.LookupMiss
		}
		if err := json.Unmarshal([]byte(cached), &user); err != nil || user.ID != id {
			return cache.LookupError
		}
		return cache.LookupHit
	})
	if outcome == cache.LookupHit {
		return &user, nil
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		c.logger.Error(stacktrace.Propagatef(err, "cannot read user lookup cache for [%s]", id))
		return load(ctx, id)
	}

	// Reserve the missing entry before reading SQL. A writer's DEL removes this
	// token, preventing an older in-flight read from repopulating the cache.
	token := "loading:" + uuid.NewString()
	reserved, err := c.RedisClient().SetNX(cacheCtx, key, token, userLookupCacheTTL).Result()
	cancelCache()
	if err != nil {
		c.logger.Error(stacktrace.Propagatef(err, "cannot reserve user lookup cache for [%s]", id))
	}
	loaded, loadErr := load(ctx, id)
	if !reserved {
		return loaded, loadErr
	}
	var data []byte
	if loadErr == nil {
		data, err = json.Marshal(loaded)
		if err != nil {
			c.logger.Error(stacktrace.Propagatef(err, "cannot encode cached user [%s]", id))
		}
	}
	finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), userLookupRedisBudget)
	defer cancelFinish()
	if err := finishUserLookup.Run(finishCtx, c.RedisClient(), []string{key}, token, string(data), userLookupCacheTTL.Milliseconds()).Err(); err != nil {
		c.logger.Error(stacktrace.Propagatef(err, "cannot finish user lookup cache for [%s]", id))
	}
	return loaded, loadErr
}

// Invalidate removes the snapshot and cancels any in-flight cache fill.
func (c *UserLookupCache) Invalidate(ctx context.Context, id entities.UserID) {
	if c == nil {
		return
	}
	// SQL may already have committed when the request is cancelled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), userLookupRedisBudget)
	defer cancel()
	key := userLookupCacheKey(id)
	if err := c.RedisClient().Del(ctx, key).Err(); err != nil {
		c.logger.Error(stacktrace.Propagatef(err, "cannot invalidate cached user [%s]", id))
	}
	c.loads.Forget(key)
}

func cloneUserLookup(user *entities.User) *entities.User {
	copy := *user
	copy.ActivePhoneID = cloneUserLookupPointer(user.ActivePhoneID)
	copy.SubscriptionID = cloneUserLookupPointer(user.SubscriptionID)
	copy.SubscriptionStatus = cloneUserLookupPointer(user.SubscriptionStatus)
	copy.SubscriptionRenewsAt = cloneUserLookupPointer(user.SubscriptionRenewsAt)
	copy.SubscriptionEndsAt = cloneUserLookupPointer(user.SubscriptionEndsAt)
	return &copy
}

func cloneUserLookupPointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
