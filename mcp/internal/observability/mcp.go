package observability

import (
	"context"
	"fmt"
	"time"

	"github.com/NdoleStudio/httpsms/mcp/internal/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const mcpInstrumentationName = "github.com/NdoleStudio/httpsms/mcp"

// MCPMiddleware counts inbound tool calls and traces and logs MCP methods. It
// deliberately records only bounded protocol metadata: method, direction,
// outcome, and tool/prompt name. Arguments, prompt text, sampled messages,
// resource URIs, response content, tokens, and request metadata are never
// recorded.
func MCPMiddleware(logger zerolog.Logger, direction string, kind trace.SpanKind) mcp.Middleware {
	tracer := otel.Tracer(mcpInstrumentationName)
	calls, err := otel.Meter(mcpInstrumentationName).Int64Counter("mcp.tool.calls",
		metric.WithDescription("Authenticated inbound MCP tools/call attempts"),
		metric.WithUnit("{call}"))
	if err != nil {
		otel.Handle(err)
	}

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
			span.SetAttributes(attribute.String("mcp.outcome", outcome))
			if direction == "receive" && method == "tools/call" {
				client, source := toolClient(ctx, req)
				labels := []attribute.KeyValue{
					attribute.String("mcp.client.name", client),
					attribute.String("mcp.client.source", source),
				}
				span.SetAttributes(labels...)
				attributes = append(attributes, labels...)
				if calls != nil {
					calls.Add(ctx, 1, metric.WithAttributes(labels...), metric.WithAttributes(attribute.String("mcp.outcome", outcome)))
				}
			}
			span.AddEvent("mcp.response", trace.WithAttributes(
				attribute.String("mcp.outcome", outcome),
			))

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
