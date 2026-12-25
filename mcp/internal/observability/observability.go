// Package observability bootstraps the httpSMS MCP service's structured
// logging, metrics, and distributed tracing, following the same conventions as the
// httpSMS API: local console logs, Axiom in production, W3C trace
// context propagation, and an OpenTelemetry tracer provider that exports to
// whichever backend is configured through the environment (or exports
// nowhere, in local development, when none is configured).
package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	axiomzerolog "github.com/axiomhq/axiom-go/adapters/zerolog"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/NdoleStudio/httpsms/mcp/internal/config"
)

// An explicit OTLP endpoint overrides Axiom for the corresponding signal.
const (
	otlpEndpointEnv        = "OTEL_EXPORTER_OTLP_ENDPOINT"
	otlpTracesEndpointEnv  = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	otlpMetricsEndpointEnv = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	axiomTokenEnv          = "AXIOM_TOKEN"
	axiomEventsDatasetEnv  = "AXIOM_DATASET_EVENTS"
	axiomMetricsDatasetEnv = "AXIOM_DATASET_METRICS"
	axiomOTLPEndpointEnv   = "AXIOM_OTLP_ENDPOINT"
	defaultAxiomEndpoint   = "us-east-1.aws.edge.axiom.co"
)

// New configures zerolog, W3C propagation, and OpenTelemetry tracing and
// metrics. Shutdown flushes both providers before closing the logger.
//
// Without a destination, local traces and metrics are not exported.
func New(ctx context.Context, serviceName string, version string) (zerolog.Logger, func(context.Context) error, error) {
	logger, closeLogger, err := newLogger(serviceName, version)
	if err != nil {
		return zerolog.Nop(), noopShutdown, err
	}
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	res, err := resource.Merge(
		resource.Default(),
		resource.NewSchemaless(
			semconv.ServiceName(serviceName),
			semconv.ServiceVersion(version),
		),
	)
	if err != nil {
		closeLogger()
		return logger, noopShutdown, fmt.Errorf("observability: cannot build resource: %w", err)
	}

	options := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}

	traceOptions, exportTraces := traceExporterOptions()
	if exportTraces {
		exporter, err := otlptracehttp.New(ctx, traceOptions...)
		if err != nil {
			closeLogger()
			return logger, noopShutdown, fmt.Errorf("observability: cannot create OTLP trace exporter: %w", err)
		}
		options = append(options, sdktrace.WithBatcher(exporter))
	}

	provider := sdktrace.NewTracerProvider(options...)
	meters, err := newMeterProvider(ctx, res)
	if err != nil {
		_ = provider.Shutdown(ctx)
		closeLogger()
		return zerolog.Nop(), noopShutdown, err
	}
	otel.SetTracerProvider(provider)
	otel.SetMeterProvider(meters)

	shutdown := func(shutdownCtx context.Context) error {
		err := errors.Join(meters.Shutdown(shutdownCtx), provider.Shutdown(shutdownCtx))
		closeLogger()
		return err
	}

	return logger, shutdown, nil
}

func newMeterProvider(ctx context.Context, res *resource.Resource) (*sdkmetric.MeterProvider, error) {
	options := []sdkmetric.Option{sdkmetric.WithResource(res)}
	var exporterOptions []otlpmetrichttp.Option
	if os.Getenv(otlpEndpointEnv) == "" && os.Getenv(otlpMetricsEndpointEnv) == "" {
		dataset := os.Getenv(axiomMetricsDatasetEnv)
		if !useAxiom() || dataset == "" {
			return sdkmetric.NewMeterProvider(options...), nil
		}
		exporterOptions = append(exporterOptions,
			otlpmetrichttp.WithEndpoint(axiomEndpoint()),
			otlpmetrichttp.WithHeaders(map[string]string{
				"Authorization":   "Bearer " + os.Getenv(axiomTokenEnv),
				"X-Axiom-Dataset": dataset,
			}))
	}
	// Deltas count even the first batch from a short-lived Cloud Run instance.
	exporterOptions = append(exporterOptions, otlpmetrichttp.WithTemporalitySelector(func(kind sdkmetric.InstrumentKind) metricdata.Temporality {
		if kind == sdkmetric.InstrumentKindCounter {
			return metricdata.DeltaTemporality
		}
		return sdkmetric.DefaultTemporalitySelector(kind)
	}))
	exporter, err := otlpmetrichttp.New(ctx, exporterOptions...)
	if err != nil {
		return nil, fmt.Errorf("observability: cannot create OTLP metric exporter: %w", err)
	}
	reader := sdkmetric.NewPeriodicReader(exporter, sdkmetric.WithInterval(30*time.Second))
	options = append(options, sdkmetric.WithReader(reader), sdkmetric.WithView(func(instrument sdkmetric.Instrument) (sdkmetric.Stream, bool) {
		// Do not change the API's existing HTTP metric series in the shared dataset.
		return sdkmetric.Stream{Aggregation: sdkmetric.AggregationDrop{}}, instrument.Scope.Name != mcpInstrumentationName
	}))
	return sdkmetric.NewMeterProvider(options...), nil
}

func axiomEndpoint() string {
	if endpoint := os.Getenv(axiomOTLPEndpointEnv); endpoint != "" {
		return endpoint
	}
	return defaultAxiomEndpoint
}

// traceExporterOptions selects a standard OTLP destination when configured,
// otherwise the same Axiom OTLP endpoint and events dataset used by the main
// httpSMS API. The token is passed only as an exporter header and is never
// attached to a span or log event.
func traceExporterOptions() ([]otlptracehttp.Option, bool) {
	if os.Getenv(otlpEndpointEnv) != "" || os.Getenv(otlpTracesEndpointEnv) != "" {
		return nil, true
	}
	if !useAxiom() {
		return nil, false
	}

	token := os.Getenv(axiomTokenEnv)
	dataset := os.Getenv(axiomEventsDatasetEnv)
	if token == "" || dataset == "" {
		return nil, false
	}

	return []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(axiomEndpoint()),
		otlptracehttp.WithHeaders(map[string]string{
			"Authorization":   "Bearer " + token,
			"X-Axiom-Dataset": dataset,
		}),
	}, true
}

func useAxiom() bool {
	return os.Getenv("ENV") == config.EnvironmentProduction || os.Getenv("K_SERVICE") != ""
}

// Adapt Axiom's Close so zerolog.SyncWriter serializes it with pending writes.
type axiomLogWriter struct{ *axiomzerolog.Writer }

func (w axiomLogWriter) Close() error {
	w.Writer.Close()
	return nil
}

func newLogger(serviceName string, version string) (zerolog.Logger, func(), error) {
	var output io.Writer = zerolog.ConsoleWriter{Out: os.Stderr}
	closeLogger := func() {}
	environment := os.Getenv("ENV")
	if useAxiom() {
		environment = config.EnvironmentProduction
		dataset := os.Getenv(axiomEventsDatasetEnv)
		if dataset == "" || os.Getenv(axiomTokenEnv) == "" {
			return zerolog.Nop(), closeLogger, errors.New("observability: AXIOM_TOKEN and AXIOM_DATASET_EVENTS are required in production and on Cloud Run")
		}
		writer, err := axiomzerolog.New(
			axiomzerolog.SetDataset(dataset),
			axiomzerolog.SetLevels([]zerolog.Level{
				zerolog.TraceLevel,
				zerolog.DebugLevel,
				zerolog.InfoLevel,
				zerolog.WarnLevel,
				zerolog.ErrorLevel,
				zerolog.FatalLevel,
				zerolog.PanicLevel,
				zerolog.NoLevel,
			}),
		)
		if err != nil {
			return zerolog.Nop(), closeLogger, fmt.Errorf("observability: cannot create Axiom log writer: %w", err)
		}
		output = zerolog.SyncWriter(axiomLogWriter{writer})
		closeLogger = func() { _ = output.(io.Closer).Close() }
	} else if environment == "" {
		environment = "local"
	}

	instance, err := os.Hostname()
	if err != nil {
		instance = strconv.Itoa(os.Getpid())
	}
	logger := zerolog.New(output).With().
		Timestamp().
		Caller().
		Str(string(semconv.ServiceInstanceIDKey), instance).
		Str(string(semconv.DeploymentEnvironmentKey), environment).
		Str("service", serviceName).
		Str("version", version).
		Logger()

	return logger, closeLogger, nil
}

// noopShutdown is returned alongside a non-nil error from New, so callers can
// always defer the returned shutdown function unconditionally.
func noopShutdown(context.Context) error {
	return nil
}
