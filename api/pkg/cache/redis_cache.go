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

// LookupResult classifies the outcome of a Redis cache lookup.
type LookupResult string

// LookupHit, LookupMiss, and LookupError are the observed lookup outcomes.
const (
	LookupHit   LookupResult = "hit"
	LookupMiss  LookupResult = "miss"
	LookupError LookupResult = "error"
)

// RedisCache shares Redis operations and lookup metrics between named caches.
type RedisCache struct {
	tracer   telemetry.Tracer
	client   *redis.Client
	duration metric.Float64Histogram
	name     string
}

// NewRedisCache creates a new instance of RedisCache
func NewRedisCache(tracer telemetry.Tracer, client *redis.Client, duration metric.Float64Histogram, name string) *RedisCache {
	return &RedisCache{
		tracer:   tracer,
		client:   client,
		duration: duration,
		name:     name,
	}
}

// Get an item from the redis cache
func (cache *RedisCache) Get(ctx context.Context, key string) (value string, err error) {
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
func (cache *RedisCache) Set(ctx context.Context, key string, value string, ttl time.Duration) error {
	ctx, span := cache.tracer.Start(ctx)
	defer span.End()

	err := cache.RedisClient().Set(ctx, key, value, ttl).Err()
	if err != nil {
		return cache.tracer.WrapErrorSpan(span, stacktrace.Propagatef(err, "cannot set item in redis"))
	}
	return nil
}

// RedisClient provides access to atomic, cache-specific Redis operations.
func (cache *RedisCache) RedisClient() *redis.Client {
	return cache.client
}

// Lookup times one Redis GET, excluding optional value classification.
func (cache *RedisCache) Lookup(ctx context.Context, key string, classify func(string) LookupResult) (string, LookupResult, error) {
	start := time.Now()
	value, err := cache.client.Get(ctx, key).Result()
	elapsed := time.Since(start)
	result := LookupHit
	switch {
	case errors.Is(err, redis.Nil):
		result = LookupMiss
	case err != nil:
		result = LookupError
	case classify != nil:
		result = classify(value)
	}
	cache.duration.Record(ctx, float64(elapsed)/float64(time.Millisecond), metric.WithAttributes(
		attribute.String("cache.name", cache.name),
		attribute.String("cache.result", string(result)),
	))
	if err != nil {
		return value, result, stacktrace.Propagatef(err, "cannot look up entry in cache [%s]", cache.name)
	}
	return value, result, nil
}
