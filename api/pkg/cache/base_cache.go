package cache

import (
	"context"
	"errors"
	"time"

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

// BaseCache shares Redis lookup timing and outcome metrics between caches.
type BaseCache struct {
	client   *redis.Client
	duration metric.Float64Histogram
	name     string
}

// NewBaseCache creates a named cache without recording synthetic observations.
func NewBaseCache(client *redis.Client, duration metric.Float64Histogram, name string) *BaseCache {
	return &BaseCache{client: client, duration: duration, name: name}
}

// RedisClient provides access to atomic, cache-specific Redis operations.
func (cache *BaseCache) RedisClient() *redis.Client {
	return cache.client
}

// Lookup times one Redis GET, excluding optional value classification.
func (cache *BaseCache) Lookup(ctx context.Context, key string, classify func(string) LookupResult) (string, LookupResult, error) {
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
