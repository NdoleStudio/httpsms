package cache

import (
	"context"
	"errors"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/NdoleStudio/stacktrace"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// redisCache is the Cache implementation in redis
type redisCache struct {
	tracer  telemetry.Tracer
	client  *redis.Client
	lookups metric.Int64Counter
	name    string
}

// NewRedisCache creates a new instance of RedisCache
func NewRedisCache(tracer telemetry.Tracer, client *redis.Client, lookups metric.Int64Counter, name string) Cache {
	for _, outcome := range []string{"hit", "miss", "error"} {
		lookups.Add(context.Background(), 0, metric.WithAttributes(
			attribute.String("cache.name", name),
			attribute.String("cache.result", outcome),
		))
	}
	return &redisCache{
		tracer:  tracer,
		client:  client,
		lookups: lookups,
		name:    name,
	}
}

// Get an item from the redis cache
func (cache *redisCache) Get(ctx context.Context, key string) (value string, err error) {
	ctx, span := cache.tracer.Start(ctx)
	defer span.End()

	response, err := cache.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		cache.lookups.Add(ctx, 1, metric.WithAttributes(
			attribute.String("cache.name", cache.name),
			attribute.String("cache.result", "miss"),
		))
		return "", stacktrace.Propagatef(err, "no item found in redis with key [%s]", key)
	}
	if err != nil {
		cache.lookups.Add(ctx, 1, metric.WithAttributes(
			attribute.String("cache.name", cache.name),
			attribute.String("cache.result", "error"),
		))
		return "", stacktrace.Propagatef(err, "cannot get item in redis with key [%s]", key)
	}
	cache.lookups.Add(ctx, 1, metric.WithAttributes(
		attribute.String("cache.name", cache.name),
		attribute.String("cache.result", "hit"),
	))
	return response, nil
}

// Set an item in the redis cache
func (cache *redisCache) Set(ctx context.Context, key string, value string, ttl time.Duration) error {
	ctx, span := cache.tracer.Start(ctx)
	defer span.End()

	err := cache.client.Set(ctx, key, value, ttl).Err()
	if err != nil {
		return cache.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot set item in redis"))
	}
	return nil
}
