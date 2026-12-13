package middlewares

import (
	"context"
	"strings"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/entities"
	ttlCache "github.com/patrickmn/go-cache"
	"golang.org/x/sync/singleflight"
)

type rateLimitUserLoader interface {
	Load(context.Context, entities.UserID) (*entities.User, error)
}

type rateLimitPlans struct {
	users rateLimitUserLoader
	cache *ttlCache.Cache
	loads singleflight.Group
}

func newRateLimitPlans(users rateLimitUserLoader) *rateLimitPlans {
	return &rateLimitPlans{users: users, cache: ttlCache.New(time.Minute, time.Minute)}
}

func (p *rateLimitPlans) forUser(ctx context.Context, userID entities.UserID) (entities.SubscriptionName, error) {
	key := string(userID)
	if cached, ok := p.cache.Get(key); ok {
		return cached.(entities.SubscriptionName), nil
	}

	// Shared loads and cache entries must not retain Fiber's reusable request buffers.
	key = strings.Clone(key)
	plan, err, _ := p.loads.Do(key, func() (any, error) {
		return p.load(ctx, key)
	})
	if err != nil {
		return "", err
	}
	return plan.(entities.SubscriptionName), nil
}

func (p *rateLimitPlans) load(ctx context.Context, key string) (entities.SubscriptionName, error) {
	// Another request may have populated the cache before this load won singleflight.
	if cached, ok := p.cache.Get(key); ok {
		return cached.(entities.SubscriptionName), nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	user, err := p.users.Load(ctx, entities.UserID(key))
	if err != nil {
		return "", err
	}
	p.cache.SetDefault(key, user.SubscriptionName)
	return user.SubscriptionName, nil
}
