package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
	collectormetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestToolMetricsPreserveBodyReadErrors(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		require.NoError(t, provider.Shutdown(context.Background()))
	})
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_phones"}}`
	readErr := errors.New("interrupted")
	for _, tc := range []struct {
		name string
		body io.Reader
	}{
		{"interrupted", io.MultiReader(strings.NewReader(call), iotest.ErrReader(readErr))},
		{"oversized", strings.NewReader(call + " ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", tc.body)
			handler := WithRejectedToolCalls(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				var body strings.Builder
				_, err := io.Copy(&body, r.Body)
				require.Equal(t, call, body.String())
				if tc.name == "interrupted" {
					require.ErrorIs(t, err, readErr)
				} else {
					var tooLarge *http.MaxBytesError
					require.ErrorAs(t, err, &tooLarge)
				}
			}), int64(len(call)))
			handler.ServeHTTP(httptest.NewRecorder(), req)
		})
	}
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &data))
	require.Len(t, data.ScopeMetrics, 1)
	points := data.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64]).DataPoints
	require.Len(t, points, 1)
	require.EqualValues(t, 2, points[0].Value)
	outcome, _ := points[0].Attributes.Value("mcp.outcome")
	require.Equal(t, "error", outcome.AsString())
}

func TestInboundToolCallMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		require.NoError(t, provider.Shutdown(context.Background()))
	})
	receive := MCPMiddleware(zerolog.Nop(), "receive", trace.SpanKindServer)
	send := MCPMiddleware(zerolog.Nop(), "send", trace.SpanKindClient)
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{}, nil
	}
	req := &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "send_sms", Meta: mcp.Meta{
			mcp.MetaKeyClientInfo: map[string]any{"name": "claude-code", "version": "private-version"},
		}},
		Extra: &mcp.RequestExtra{Header: http.Header{"User-Agent": {"GitHubCopilotChat/0.1 private-agent"}}},
	}
	for range 2 {
		_, err := receive(next)(t.Context(), "tools/call", req)
		require.NoError(t, err)
	}
	_, _ = receive(next)(t.Context(), "tools/list", &mcp.ListToolsRequest{Params: &mcp.ListToolsParams{}})
	_, _ = send(next)(t.Context(), "tools/call", req)
	req.Params.Meta = mcp.Meta{mcp.MetaKeyClientInfo: map[string]any{"name": "GitHub Copilot CLI"}}
	_, _ = receive(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{IsError: true}, nil
	})(t.Context(), "tools/call", req)
	req.Params.Meta = nil
	req.Params.Name = "private-tool"
	_, _ = receive(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, errors.New("private-error")
	})(t.Context(), "tools/call", req)

	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &data))
	require.Len(t, data.ScopeMetrics, 1)
	metrics := data.ScopeMetrics[0].Metrics
	require.Len(t, metrics, 1)
	require.Equal(t, "mcp.tool.calls", metrics[0].Name)
	calls := metrics[0].Data.(metricdata.Sum[int64])
	require.True(t, calls.IsMonotonic)
	counts := map[string]int64{}
	for _, point := range calls.DataPoints {
		client, _ := point.Attributes.Value("mcp.client.name")
		source, _ := point.Attributes.Value("mcp.client.source")
		outcome, _ := point.Attributes.Value("mcp.outcome")
		counts[client.AsString()+":"+source.AsString()+":"+outcome.AsString()] += point.Value
	}
	require.Equal(t, map[string]int64{"Claude:client_info:success": 2, "Copilot:client_info:error": 1, "Other:unknown:error": 1}, counts)
	require.NotContains(t, fmt.Sprint(data), "private-")
}

func TestShutdownExportsDeltaToolCalls(t *testing.T) {
	received := make(chan []byte, 2)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/metrics" {
			body, _ := io.ReadAll(r.Body)
			received <- body
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer collector.Close()
	t.Setenv("ENV", "local")
	t.Setenv("K_SERVICE", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", collector.URL+"/v1/metrics")
	previousMeter, previousTracer, previousPropagator := otel.GetMeterProvider(), otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer otel.SetMeterProvider(previousMeter)
	defer otel.SetTracerProvider(previousTracer)
	defer otel.SetTextMapPropagator(previousPropagator)
	_, shutdown, err := New(t.Context(), "test-mcp", "v1")
	require.NoError(t, err)
	handler := MCPMiddleware(zerolog.Nop(), "receive", trace.SpanKindServer)(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{}, nil
	})
	_, err = handler(t.Context(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "list_phones"}})
	require.NoError(t, err)
	require.NoError(t, shutdown(t.Context()))
	select {
	case body := <-received:
		var batch collectormetricspb.ExportMetricsServiceRequest
		require.NoError(t, proto.Unmarshal(body, &batch))
		for _, resource := range batch.ResourceMetrics {
			for _, scope := range resource.ScopeMetrics {
				for _, m := range scope.Metrics {
					if m.Name == "mcp.tool.calls" {
						require.Equal(t, metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA, m.GetSum().AggregationTemporality)
						require.EqualValues(t, 1, m.GetSum().DataPoints[0].GetAsInt())
						return
					}
				}
			}
		}
		t.Fatal("missing tool counter in OTLP payload")
	default:
		t.Fatal("shutdown did not flush metrics")
	}
}
