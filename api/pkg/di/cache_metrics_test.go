package di

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type cacheLookupSeries struct {
	name, result string
}

func newCacheMetricsReader(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		require.NoError(t, provider.Shutdown(context.Background()))
	})
	return reader
}

func cacheLookupCounts(t *testing.T, reader *sdkmetric.ManualReader) map[cacheLookupSeries]uint64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &data))
	counts := make(map[cacheLookupSeries]uint64)
	for _, scope := range data.ScopeMetrics {
		for _, instrument := range scope.Metrics {
			if instrument.Name != "cache.redis.lookup.duration" {
				continue
			}
			require.Equal(t, "ms", instrument.Unit)
			histogram, ok := instrument.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			for _, point := range histogram.DataPoints {
				require.Equal(t, 2, point.Attributes.Len(), "cache metrics must not include keys or user identifiers")
				name, found := point.Attributes.Value("cache.name")
				require.True(t, found)
				result, found := point.Attributes.Value("cache.result")
				require.True(t, found)
				require.GreaterOrEqual(t, point.Sum, float64(0), "fast lookups may be below the clock resolution")
				counts[cacheLookupSeries{name.AsString(), result.AsString()}] += point.Count
			}
		}
	}
	return counts
}

func TestCacheLookupsRecordDurationsByNameAndOutcome(t *testing.T) {
	reader := newCacheMetricsReader(t)
	container, _, server, _ := newUserLookupTestContainers(t)
	users := container.UserRepository()
	notifications := container.Cache("email_notifications")
	require.Empty(t, cacheLookupCounts(t, reader), "constructors must not add synthetic histogram observations")

	require.NoError(t, notifications.Set(t.Context(), "notification", "sent", time.Minute))
	_, err := notifications.Get(t.Context(), "notification")
	require.NoError(t, err)
	_, err = notifications.Get(t.Context(), "missing")
	require.Error(t, err)
	_, err = users.Load(t.Context(), "owner")
	require.NoError(t, err)
	_, err = users.Load(t.Context(), "owner")
	require.NoError(t, err)

	server.SetError("ERR unavailable")
	_, err = notifications.Get(t.Context(), "notification")
	require.Error(t, err)
	user, err := users.Load(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, "owner@example.test", user.Email)

	require.Equal(t, map[cacheLookupSeries]uint64{
		{"email_notifications", "hit"}:   1,
		{"email_notifications", "miss"}:  1,
		{"email_notifications", "error"}: 1,
		{"user_lookup", "hit"}:           1,
		{"user_lookup", "miss"}:          1,
		{"user_lookup", "error"}:         1,
	}, cacheLookupCounts(t, reader))
}

func TestUserCacheHistogramDistinguishesSnapshotsFromReservations(t *testing.T) {
	for _, test := range []struct {
		name, value, result string
	}{
		{"reservation", "loading:another-instance", "miss"},
		{"invalid JSON", "not json", "error"},
		{"wrong user", `{"id":"another-user"}`, "error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader := newCacheMetricsReader(t)
			container, _, server, _ := newUserLookupTestContainers(t)
			users := container.UserRepository()
			_, err := users.Load(t.Context(), "owner")
			require.NoError(t, err)
			keys := server.Keys()
			require.Len(t, keys, 1)
			require.NoError(t, server.Set(keys[0], test.value))
			user, err := users.Load(t.Context(), "owner")
			require.NoError(t, err)
			require.Equal(t, "owner@example.test", user.Email)

			expected := map[cacheLookupSeries]uint64{{"user_lookup", "miss"}: 1}
			expected[cacheLookupSeries{"user_lookup", test.result}]++
			require.Equal(t, expected, cacheLookupCounts(t, reader))
		})
	}
}
