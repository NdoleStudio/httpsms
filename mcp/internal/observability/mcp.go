package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/NdoleStudio/httpsms/mcp/internal/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const mcpInstrumentationName = "github.com/NdoleStudio/httpsms/mcp"

func toolCallCounter() metric.Int64Counter {
	calls, err := otel.Meter(mcpInstrumentationName).Int64Counter("mcp.tool.calls",
		metric.WithDescription("Authenticated inbound MCP tools/call attempts"),
		metric.WithUnit("{call}"))
	if err != nil {
		otel.Handle(err)
	}
	return calls
}

type dispatchedCallsKey struct{}

type dispatchedCalls struct {
	mu     sync.Mutex
	counts map[string]int64
}

// Match by explicit message metadata only. A legacy initialize in the same
// batch can supply a session client to the SDK that isn't on the wire here.
func messageFamily(req mcp.Request) string {
	call, ok := req.(*mcp.CallToolRequest)
	if !ok || call == nil || call.Params == nil {
		return ""
	}
	message := &mcp.CallToolRequest{Params: call.Params}
	if info := message.ClientInfo(); info != nil {
		return auth.ClientFamily(info.Name)
	}
	return ""
}

type replayBody struct {
	reader *bytes.Reader
	io.Closer
	readErr error
}

func (b *replayBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err == io.EOF && b.readErr != nil {
		return n, b.readErr
	}
	return n, err
}

// WithRejectedToolCalls runs inside bearer authentication. The SDK can reject
// headers before reading the body, or params before invoking MCPMiddleware.
func WithRejectedToolCalls(next http.Handler, maxBytes int64) http.Handler {
	calls := toolCallCounter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls == nil || r.Method != http.MethodPost || r.Body == nil {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
		dispatched := &dispatchedCalls{counts: make(map[string]int64)}
		ctx := context.WithValue(r.Context(), dispatchedCallsKey{}, dispatched)
		r = r.WithContext(ctx)
		r.Body = &replayBody{bytes.NewReader(body), r.Body, err}
		next.ServeHTTP(w, r)
		// Even on read errors the bounded prefix can hold a complete envelope.
		// The stateless transport finishes dispatch before returning. Legacy
		// batch members may execute concurrently and report distinct clients.
		dispatched.mu.Lock()
		defer dispatched.mu.Unlock()
		for _, req := range toolAttempts(body, len(dispatched.counts) != 0) {
			key := messageFamily(req)
			if dispatched.counts[key] > 0 {
				dispatched.counts[key]--
				continue
			}
			client, source := toolClient(ctx, req)
			calls.Add(ctx, 1, metric.WithAttributes(
				attribute.String("mcp.client.name", client),
				attribute.String("mcp.client.source", source),
				attribute.String("mcp.outcome", "error"),
			))
		}
	})
}

func toolAttempts(body []byte, dispatched bool) []*mcp.CallToolRequest {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	var messages []json.RawMessage
	if body[0] == '[' {
		if json.Unmarshal(body, &messages) != nil {
			return nil
		}
	} else if dispatched {
		return nil
	} else {
		messages = []json.RawMessage{body}
	}
	var attempts []*mcp.CallToolRequest
	for _, raw := range messages {
		msg, err := jsonrpc.DecodeMessage(raw)
		call, ok := msg.(*jsonrpc.Request)
		if err != nil || !ok || !call.IsCall() || call.Method != "tools/call" {
			continue
		}
		var params struct {
			Meta mcp.Meta `json:"_meta"`
		}
		if json.Unmarshal(call.Params, &params) != nil {
			params.Meta = nil
		}
		attempts = append(attempts, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: params.Meta}})
	}
	return attempts
}

// MCPMiddleware counts inbound tool calls and traces and logs MCP methods. It
// deliberately records only bounded protocol metadata: method, direction,
// outcome, client family and source, and tool/prompt name. Arguments, prompt text,
// sampled messages, resource URIs, response content, tokens, and raw metadata are never
// recorded.
func MCPMiddleware(logger zerolog.Logger, direction string, kind trace.SpanKind) mcp.Middleware {
	tracer := otel.Tracer(mcpInstrumentationName)
	calls := toolCallCounter()

	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
			attributes := []attribute.KeyValue{
				attribute.String("rpc.system", "mcp"),
				attribute.String("rpc.method", method),
				attribute.String("mcp.message.direction", direction),
			}
			ctx, span := tracer.Start(
				ctx,
				"mcp "+method,
				trace.WithSpanKind(kind),
				trace.WithAttributes(attributes...),
			)
			defer span.End()

			start := time.Now()
			span.AddEvent("mcp.request", trace.WithAttributes(
				attribute.String("mcp.message.direction", direction),
			))

			result, err = next(ctx, method, req)

			outcome := "success"
			errorType := ""
			if err != nil {
				errorType = fmt.Sprintf("%T", err)
			} else {
				// Unknown tool/prompt names are caller input until dispatch
				// succeeds. Do not copy rejected identifiers into telemetry.
				names := safeRequestAttributes(req)
				span.SetAttributes(names...)
				attributes = append(attributes, names...)
				if tool, ok := result.(*mcp.CallToolResult); ok && tool != nil && tool.IsError {
					errorType = "tool_error"
				}
			}
			level := zerolog.InfoLevel
			if errorType != "" {
				level = zerolog.ErrorLevel
				outcome = "error"
				span.SetAttributes(attribute.String("error.type", errorType))
				span.SetStatus(codes.Error, "MCP method failed")
			} else {
				span.SetStatus(codes.Ok, "")
			}
			outcomeAttr := attribute.String("mcp.outcome", outcome)
			span.SetAttributes(outcomeAttr)
			if direction == "receive" && method == "tools/call" {
				client, source := toolClient(ctx, req)
				if dispatched, ok := ctx.Value(dispatchedCallsKey{}).(*dispatchedCalls); ok {
					dispatched.mu.Lock()
					dispatched.counts[messageFamily(req)]++
					dispatched.mu.Unlock()
				}
				clientAttr := attribute.String("mcp.client.name", client)
				sourceAttr := attribute.String("mcp.client.source", source)
				span.SetAttributes(clientAttr, sourceAttr)
				attributes = append(attributes, clientAttr, sourceAttr)
				if calls != nil {
					calls.Add(ctx, 1, metric.WithAttributes(clientAttr, sourceAttr, outcomeAttr))
				}
			}
			span.AddEvent("mcp.response", trace.WithAttributes(outcomeAttr))

			event := logger.WithLevel(level)
			if errorType != "" {
				event.Str("error.type", errorType)
			}
			spanContext := span.SpanContext()
			if spanContext.IsValid() {
				event = event.
					Str("trace_id", spanContext.TraceID().String()).
					Str("span_id", spanContext.SpanID().String())
			}
			for _, attr := range attributes {
				event.Str(string(attr.Key), attr.Value.AsString())
			}
			event.
				Str("outcome", outcome).
				Dur("duration", time.Since(start)).
				Msg("mcp request")

			return result, err
		}
	}
}

func toolClient(ctx context.Context, req mcp.Request) (string, string) {
	call, ok := req.(*mcp.CallToolRequest)
	if ok && call != nil && call.Params != nil {
		if info := call.ClientInfo(); info != nil {
			if family := auth.ClientFamily(info.Name); family != "" {
				return family, "client_info"
			}
		}
	}
	if principal, ok := auth.PrincipalFromContext(ctx); ok {
		if family := auth.ClientFamily(principal.ClientFamily); family != "" {
			return family, "oauth"
		}
	}
	// Older grants predate the client_family hint.
	if id, _ := auth.ClientIDFromContext(ctx); id == "https://github.com/copilot/cli/client-metadata.json" {
		return "Copilot", "oauth"
	}
	return "Other", "unknown"
}

func safeRequestAttributes(req mcp.Request) []attribute.KeyValue {
	if req == nil || req.GetParams() == nil {
		return nil
	}

	switch params := req.GetParams().(type) {
	case *mcp.CallToolParamsRaw:
		if params != nil {
			return []attribute.KeyValue{attribute.String("mcp.tool.name", params.Name)}
		}
	case *mcp.GetPromptParams:
		if params != nil {
			return []attribute.KeyValue{attribute.String("mcp.prompt.name", params.Name)}
		}
	}
	return nil
}
