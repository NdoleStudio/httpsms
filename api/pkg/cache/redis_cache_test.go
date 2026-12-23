package cache

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/NdoleStudio/httpsms/pkg/telemetry"
	"github.com/alicebob/miniredis/v2"
	redisserver "github.com/alicebob/miniredis/v2/server"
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
	duration, err := provider.Meter("test").Float64Histogram("cache.redis.lookup.duration")
	require.NoError(t, err)
	cache := NewRedisCache(telemetry.NewOtelLogger("test", nil), client, duration, "email_notifications")
	otherCache := NewRedisCache(telemetry.NewOtelLogger("test", nil), client, duration, "webhooks")
	require.Empty(t, redisLookupCounts(t, reader))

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

	require.Equal(t, map[redisLookupSeries]uint64{
		{"email_notifications", "hit"}:   3,
		{"email_notifications", "miss"}:  2,
		{"email_notifications", "error"}: 1,
		{"webhooks", "miss"}:             1,
	}, redisLookupCounts(t, reader))
}

func TestRedisCacheLookupMeasuresRedisWithoutClassificationTime(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	duration, err := provider.Meter("test").Float64Histogram("cache.redis.lookup.duration")
	require.NoError(t, err)
	cache := NewRedisCache(telemetry.NewOtelLogger("test", nil), client, duration, "test")
	require.NoError(t, client.Set(t.Context(), "key", "value", time.Minute).Err())
	redisDurations := make(chan time.Duration, 1)
	server.Server().SetPreHook(func(_ *redisserver.Peer, command string, _ ...string) bool {
		if strings.EqualFold(command, "get") {
			start := time.Now()
			time.Sleep(10 * time.Millisecond)
			redisDurations <- time.Since(start)
		}
		return false
	})

	start := time.Now()
	var classificationStarted time.Time
	value, result, err := cache.Lookup(t.Context(), "key", func(string) LookupResult {
		classificationStarted = time.Now()
		time.Sleep(20 * time.Millisecond)
		return LookupHit
	})
	require.NoError(t, err)
	require.Equal(t, "value", value)
	require.Equal(t, LookupHit, result)

	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &data))
	require.Len(t, data.ScopeMetrics, 1)
	require.Len(t, data.ScopeMetrics[0].Metrics, 1)
	histogram := data.ScopeMetrics[0].Metrics[0].Data.(metricdata.Histogram[float64])
	require.Len(t, histogram.DataPoints, 1)
	require.EqualValues(t, 1, histogram.DataPoints[0].Count)
	require.GreaterOrEqual(t, histogram.DataPoints[0].Sum, float64(<-redisDurations)/float64(time.Millisecond))
	require.LessOrEqual(t, histogram.DataPoints[0].Sum, float64(classificationStarted.Sub(start))/float64(time.Millisecond),
		"classification must not inflate Redis lookup duration")
}

type redisLookupSeries struct {
	name, result string
}

func redisLookupCounts(t *testing.T, reader *sdkmetric.ManualReader) map[redisLookupSeries]uint64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &data))
	counts := make(map[redisLookupSeries]uint64)
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "cache.redis.lookup.duration" {
				continue
			}
			histogram, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			for _, point := range histogram.DataPoints {
				require.Equal(t, 2, point.Attributes.Len(), "only cache name and outcome should be metric attributes")
				name, ok := point.Attributes.Value("cache.name")
				require.True(t, ok)
				outcome, ok := point.Attributes.Value("cache.result")
				require.True(t, ok)
				require.GreaterOrEqual(t, point.Sum, float64(0))
				counts[redisLookupSeries{name.AsString(), outcome.AsString()}] += point.Count
			}
		}
	}
	return counts
}
