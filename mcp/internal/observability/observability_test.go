package observability

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalLoggerUsesConsoleEvenWithAxiomConfigured(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("K_SERVICE", "")
	t.Setenv("AXIOM_URL", "http://127.0.0.1:1")
	t.Setenv(axiomTokenEnv, "xaat-test")
	t.Setenv(axiomEventsDatasetEnv, "test")
	output, err := os.CreateTemp(t.TempDir(), "console")
	require.NoError(t, err)
	defer output.Close()
	stderr := os.Stderr
	os.Stderr = output
	defer func() { os.Stderr = stderr }()
	logger, closeLogger, err := newLogger("test-mcp", "v1")
	require.NoError(t, err)
	logger.Info().Msg("started")
	closeLogger()
	_, err = output.Seek(0, io.SeekStart)
	require.NoError(t, err)
	data, err := io.ReadAll(output)
	require.NoError(t, err)
	assert.Contains(t, string(data), "started")
	assert.Contains(t, string(data), "test-mcp")
	assert.False(t, json.Valid(data))
}

func TestProductionAndCloudRunRequireAxiom(t *testing.T) {
	for _, env := range []struct{ environment, service string }{{"production", ""}, {"local", "mcp"}} {
		t.Setenv("ENV", env.environment)
		t.Setenv("K_SERVICE", env.service)
		t.Setenv(axiomTokenEnv, "xaat-test")
		t.Setenv(axiomEventsDatasetEnv, "")
		_, _, err := newLogger("test-mcp", "v1")
		require.ErrorContains(t, err, "AXIOM_DATASET_EVENTS")
	}
}

func TestProductionLoggerFlushesStructuredEvents(t *testing.T) {
	events := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.URL.Path, "/events/")
		reader, err := zstd.NewReader(r.Body)
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer reader.Close()
		var event map[string]any
		if assert.NoError(t, json.NewDecoder(reader).Decode(&event)) {
			events <- event
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	t.Setenv("ENV", "production")
	t.Setenv("AXIOM_URL", server.URL)
	t.Setenv(axiomTokenEnv, "xaat-test")
	t.Setenv(axiomEventsDatasetEnv, "events")
	logger, closeLogger, err := newLogger("test-mcp", "v1")
	require.NoError(t, err)
	logger.Error().Str("trace_id", "test-trace").Msg("startup failed")
	closeLogger()
	select {
	case event := <-events:
		assert.Equal(t, "startup failed", event["message"])
		assert.Equal(t, "error", event["level"])
		assert.Equal(t, "test-mcp", event["service"])
		assert.Equal(t, "test-trace", event["trace_id"])
		assert.Equal(t, "production", event["deployment.environment"])
		assert.NotEmpty(t, event["caller"])
	default:
		t.Fatal("logger closed before Axiom received the event")
	}
}
