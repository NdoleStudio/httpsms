package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestRedisCache_GetRecordsLookupOutcomesByCacheName(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(ctx)) })
	lookups, err := provider.Meter("test").Int64Counter("cache.redis.lookups")
	require.NoError(t, err)
	cache := NewRedisCache(telemetry.NewOtelLogger("test", nil), client, lookups, "email_notifications")
	otherCache := NewRedisCache(telemetry.NewOtelLogger("test", nil), client, lookups, "webhooks")
	require.Equal(t, map[redisLookupSeries]int64{
		{"email_notifications", "hit"}:   0,
		{"email_notifications", "miss"}:  0,
		{"email_notifications", "error"}: 0,
		{"webhooks", "hit"}:              0,
		{"webhooks", "miss"}:             0,
		{"webhooks", "error"}:            0,
	}, redisLookupCounts(t, reader))

	require.NoError(t, cache.Set(ctx, "present", "value", time.Minute))
	require.NoError(t, cache.Set(ctx, "empty", "", time.Minute))
	for _, test := range []struct {
		key, value string
	}{
		{"present", "value"},
		{"present", "value"},
		{"empty", ""},
	} {
		value, err := cache.Get(ctx, test.key)
		require.NoError(t, err)
		require.Equal(t, test.value, value)
	}
	value, err := cache.Get(ctx, "missing")
	require.Empty(t, value)
	require.True(t, errors.Is(err, redis.Nil))
	_, err = otherCache.Get(ctx, "other-missing")
	require.True(t, errors.Is(err, redis.Nil))
	server.FastForward(time.Minute)
	_, err = cache.Get(ctx, "present")
	require.True(t, errors.Is(err, redis.Nil))
	server.SetError("ERR unavailable")
	_, err = cache.Get(ctx, "present")
	require.Error(t, err)
	require.False(t, errors.Is(err, redis.Nil))

	require.Equal(t, map[redisLookupSeries]int64{
		{"email_notifications", "hit"}:   3,
		{"email_notifications", "miss"}:  2,
		{"email_notifications", "error"}: 1,
		{"webhooks", "hit"}:              0,
		{"webhooks", "miss"}:             1,
		{"webhooks", "error"}:            0,
	}, redisLookupCounts(t, reader))
}

type redisLookupSeries struct {
	name, result string
}

func redisLookupCounts(t *testing.T, reader *sdkmetric.ManualReader) map[redisLookupSeries]int64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &data))
	counts := make(map[redisLookupSeries]int64)
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "cache.redis.lookups" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			require.True(t, sum.IsMonotonic)
			for _, point := range sum.DataPoints {
				require.Equal(t, 2, point.Attributes.Len(), "only cache name and outcome should be metric attributes")
				name, ok := point.Attributes.Value("cache.name")
				require.True(t, ok)
				outcome, ok := point.Attributes.Value("cache.result")
				require.True(t, ok)
				counts[redisLookupSeries{name.AsString(), outcome.AsString()}] += point.Value
			}
		}
	}
	return counts
}
