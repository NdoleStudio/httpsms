package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

func TestSDKDiagnosticsOmitUntrustedValues(t *testing.T) {
	var logs bytes.Buffer
	logger := mcpTransportLogger(zerolog.New(&logs))
	logger.With("private", slog.LogValuer(privateValue{t})).WithGroup("rpc").Warn("private request data")
	require.NotContains(t, logs.String(), "private")
	require.Contains(t, logs.String(), `"level":"warn"`)
}

type privateValue struct{ t *testing.T }

func (v privateValue) LogValue() slog.Value {
	v.t.Error("evaluated private SDK diagnostic attributes")
	return slog.StringValue("")
}

func TestPanicLogsOmitPanicValue(t *testing.T) {
	const private = "private request data"
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	handler := recoverPanicMiddleware(logger)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		panic(private)
	})
	_, err := handler(t.Context(), "tools/list", nil)
	require.Error(t, err)
	require.NotContains(t, logs.String(), private)
	require.Contains(t, logs.String(), `"panic_type":"string"`)

	logs.Reset()
	response := httptest.NewRecorder()
	withBaseMiddleware(logger, false, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(private)
	})).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.NotContains(t, logs.String(), private)
	require.Contains(t, logs.String(), `"panic_type":"string"`)
}

func TestRetryAfterAllowsTheWholeWindowToExpire(t *testing.T) {
	err := rateLimitJSONRPCError(&RateLimitError{Tool: "list_phones", RetryAfter: 1400 * time.Millisecond})
	var rpcErr *jsonrpc.Error
	require.ErrorAs(t, err, &rpcErr)
	var data rateLimitErrorData
	require.NoError(t, json.Unmarshal(rpcErr.Data, &data))
	require.Equal(t, 2, data.RetryAfterSeconds)
}
