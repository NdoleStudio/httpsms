package cache

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redisserver "github.com/alicebob/miniredis/v2/server"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestBaseCacheLookupMeasuresRedisWithoutClassificationTime(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	duration, err := provider.Meter("test").Float64Histogram("cache.redis.lookup.duration")
	require.NoError(t, err)
	cache := NewBaseCache(client, duration, "test")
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
