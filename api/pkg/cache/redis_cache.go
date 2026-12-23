package cache

import (
	"context"
	"errors"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
)

// redisCache is the Cache implementation in redis
type redisCache struct {
	*BaseCache
	tracer telemetry.Tracer
}

// NewRedisCache creates a new instance of RedisCache
func NewRedisCache(tracer telemetry.Tracer, client *redis.Client, duration metric.Float64Histogram, name string) Cache {
	return &redisCache{
		BaseCache: NewBaseCache(client, duration, name),
		tracer:    tracer,
	}
}

// Get an item from the redis cache
func (cache *redisCache) Get(ctx context.Context, key string) (value string, err error) {
	ctx, span := cache.tracer.Start(ctx)
	defer span.End()

	response, _, err := cache.Lookup(ctx, key, nil)
	if errors.Is(err, redis.Nil) {
		return "", stacktrace.Propagatef(err, "no item found in redis with key [%s]", key)
	}
	if err != nil {
		return "", stacktrace.Propagatef(err, "cannot get item in redis with key [%s]", key)
	}
	return response, nil
}

// Set an item in the redis cache
func (cache *redisCache) Set(ctx context.Context, key string, value string, ttl time.Duration) error {
	ctx, span := cache.tracer.Start(ctx)
	defer span.End()

	err := cache.RedisClient().Set(ctx, key, value, ttl).Err()
	if err != nil {
		return cache.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot set item in redis"))
	}
	return nil
}
