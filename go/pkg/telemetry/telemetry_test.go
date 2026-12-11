package telemetry

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"github.com/kagent-dev/kagent/go/pkg/telemetry/conv"
)

func restoreGlobals(t *testing.T) {
	t.Helper()
	environment := os.Environ()
	clear := func() {
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if strings.HasPrefix(name, "OTEL_") {
				_ = os.Unsetenv(name)
			}
		}
	}
	clear()
	t.Cleanup(func() {
		clear()
		for _, entry := range environment {
			name, value, _ := strings.Cut(entry, "=")
			if strings.HasPrefix(name, "OTEL_") {
				_ = os.Setenv(name, value)
			}
		}
	})
	tracer, meter, propagator := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	logger, errorHandler := otel.GetLoggerProvider(), otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetTracerProvider(tracer)
		otel.SetMeterProvider(meter)
		otel.SetTextMapPropagator(propagator)
		otel.SetLoggerProvider(logger)
		otel.SetErrorHandler(errorHandler)
	})
}

func setExporters(t *testing.T, traces, metrics, logs string) {
	t.Helper()
	t.Setenv("OTEL_TRACES_EXPORTER", traces)
	t.Setenv("OTEL_METRICS_EXPORTER", metrics)
	t.Setenv("OTEL_LOGS_EXPORTER", logs)
}

func resourceAttributes(t *testing.T, opts Options) map[string]string {
	t.Helper()
	res, err := newResource(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range res.Attributes() {
		got[string(kv.Key)] = kv.Value.String()
	}
	return got
}

func TestEnvironmentResourceAttributesOverrideFileDefaults(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "override")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "service.namespace=override")
	got := resourceAttributes(t, Options{Identity: []attribute.KeyValue{conv.KagentRuntimeKey.String(conv.KagentRuntimeClaude)}, Defaults: []attribute.KeyValue{semconv.ServiceName("fallback")}, Config: Config{ResourceAttributes: map[string]string{"service.name": "demo", "service.namespace": "team"}}})
	if got["service.name"] != "override" || got["service.namespace"] != "override" || got["kagent.runtime"] != conv.KagentRuntimeClaude {
		t.Fatal(got)
	}
}

func TestResourceDefaultsFillUnsetKeys(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	got := resourceAttributes(t, Options{Defaults: []attribute.KeyValue{semconv.ServiceName("kagent-controller")}})
	if got["service.name"] != "kagent-controller" {
		t.Fatalf("service.name = %q, want the default", got["service.name"])
	}
	if _, ok := got["kagent.runtime"]; ok {
		t.Fatal("kagent.runtime set without a runtime")
	}
}

func TestResourceIdentityOverridesFileAndEnvironment(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "kagent.runtime=forged,gen_ai.main_agent.name=forged,gen_ai.main_agent.id=forged,service.version=revision")
	got := resourceAttributes(t, Options{
		Identity: []attribute.KeyValue{
			conv.KagentRuntimeKey.String(conv.KagentRuntimeClaude),
			conv.GenAIMainAgentNameKey.String("assistant"),
			conv.GenAIMainAgentIDKey.String("team/assistant"),
		},
		Config: Config{ResourceAttributes: map[string]string{"gen_ai.main_agent.name": "file"}},
	})
	for key, want := range map[string]string{
		"kagent.runtime": conv.KagentRuntimeClaude, "gen_ai.main_agent.name": "assistant",
		"gen_ai.main_agent.id": "team/assistant", "service.version": "revision",
	} {
		if got[key] != want {
			t.Errorf("resource %s = %q, want %q", key, got[key], want)
		}
	}
}

func TestInitLeavesDisabledSignalsOff(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"exporters none": {"OTEL_TRACES_EXPORTER": "none", "OTEL_METRICS_EXPORTER": "none", "OTEL_LOGS_EXPORTER": "none"},
		"sdk disabled":   {"OTEL_TRACES_EXPORTER": "console", "OTEL_METRICS_EXPORTER": "console", "OTEL_LOGS_EXPORTER": "console", "OTEL_SDK_DISABLED": "true"},
	} {
		t.Run(name, func(t *testing.T) {
			restoreGlobals(t)
			for key, value := range env {
				t.Setenv(key, value)
			}
			providers, err := Init(t.Context(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			if providers.TracesEnabled() || providers.meter.Load() != nil || providers.logger != nil {
				t.Fatal("a disabled signal got a provider")
			}
			if err := providers.ForceFlush(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInitRejectsInvalidExporter(t *testing.T) {
	restoreGlobals(t)
	providers, err := Init(t.Context(), Options{Config: Config{Traces: &OTLPConfig{Endpoint: "file:///invalid", Protocol: "grpc"}}})
	if err == nil || !strings.Contains(err.Error(), "traces.endpoint") {
		t.Fatalf("error = %v", err)
	}
	if providers.TracesEnabled() {
		t.Fatal("invalid exporter enabled")
	}
}

func TestInitAppliesDefaultsWithoutBaggage(t *testing.T) {
	restoreGlobals(t)
	setExporters(t, "none", "none", "none")
	t.Setenv("OTEL_EXPORTER_OTLP_COMPRESSION", "none")
	if _, err := Init(t.Context(), Options{}); err != nil {
		t.Fatal(err)
	}
	if fields := otel.GetTextMapPropagator().Fields(); len(fields) != 2 || fields[0] != "traceparent" {
		t.Fatalf("propagator fields = %v, want trace context only", fields)
	}
	if got := os.Getenv("OTEL_EXPORTER_OTLP_COMPRESSION"); got != "none" {
		t.Fatalf("compression = %q, an explicit setting must win", got)
	}
}

type failingExporter struct {
	*tracetest.InMemoryExporter
	err error
}

func (e failingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return e.err
}

func TestForceFlushExportsForACanceledRequest(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	providers := &Providers{tracer: sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Hour)))}
	t.Cleanup(func() { _ = providers.Shutdown(context.Background()) })
	_, span := providers.tracer.Tracer("test").Start(t.Context(), "request")
	span.End()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := providers.ForceFlush(ctx); err != nil {
		t.Fatal(err)
	}
	if spans := exporter.GetSpans(); len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
}

func TestForceFlushReturnsExportError(t *testing.T) {
	want := errors.New("collector unavailable")
	exporter := failingExporter{InMemoryExporter: tracetest.NewInMemoryExporter(), err: want}
	providers := &Providers{tracer: sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Hour)))}
	t.Cleanup(func() { _ = providers.Shutdown(context.Background()) })
	_, span := providers.tracer.Tracer("test").Start(t.Context(), "request")
	span.End()
	if err := providers.ForceFlush(t.Context()); !errors.Is(err, want) {
		t.Fatalf("ForceFlush error = %v, want %v", err, want)
	}
}

func TestChildEnvironmentPreservesOverrides(t *testing.T) {
	got := Environment([]string{"PATH=/bin", "OTEL_PROPAGATORS=baggage", "OTEL_TRACES_EXPORTER=console", "OTEL_EXPORTER_OTLP_HEADERS=secret"}, Config{})
	if !slices.Contains(got, "PATH=/bin") || !slices.Contains(got, "OTEL_TRACES_EXPORTER=console") || !slices.Contains(got, "OTEL_PROPAGATORS=baggage") || !slices.Contains(got, "OTEL_EXPORTER_OTLP_HEADERS=secret") {
		t.Fatal(got)
	}
}

type countingMetricExporter struct {
	exports int
}

func (e *countingMetricExporter) Temporality(kind sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(kind)
}

func (e *countingMetricExporter) Aggregation(kind sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(kind)
}

func (e *countingMetricExporter) Export(context.Context, *metricdata.ResourceMetrics) error {
	e.exports++
	return nil
}

func (e *countingMetricExporter) ForceFlush(context.Context) error { return nil }

func (e *countingMetricExporter) Shutdown(context.Context) error { return nil }

func TestForceFlushExportsMetricsWithTracesOff(t *testing.T) {
	exporter := &countingMetricExporter{}
	providers := &Providers{}
	providers.meter.Store(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter, sdkmetric.WithInterval(time.Hour)))))
	t.Cleanup(func() { _ = providers.Shutdown(context.Background()) })
	counter, err := providers.meter.Load().Meter("test").Int64Counter("turns")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(t.Context(), 1)
	if err := providers.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if exporter.exports != 1 {
		t.Fatalf("metric exports = %d, want 1", exporter.exports)
	}
}

type countingFailingExporter struct {
	*tracetest.InMemoryExporter
	calls atomic.Int32
}

func (e *countingFailingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	e.calls.Add(1)
	return errors.New("collector unavailable")
}

func TestForceFlushSkipsAfterAFailureInTheSameRequest(t *testing.T) {
	exporter := &countingFailingExporter{InMemoryExporter: tracetest.NewInMemoryExporter()}
	providers := &Providers{tracer: sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Hour)))}
	t.Cleanup(func() { _ = providers.Shutdown(context.Background()) })
	request := WithFlushRecord(t.Context())
	for range 2 {
		_, span := providers.tracer.Tracer("test").Start(request, "request")
		span.End()
		_ = providers.ForceFlush(request)
	}
	if got := exporter.calls.Load(); got != 1 {
		t.Fatalf("exports in one request = %d, want 1 after the first failure", got)
	}
	_, span := providers.tracer.Tracer("test").Start(t.Context(), "next")
	span.End()
	if err := providers.ForceFlush(WithFlushRecord(t.Context())); err == nil {
		t.Fatal("a new request must try to export again")
	}
}

func TestStartMetricsGivesEachProcessItsOwnInstance(t *testing.T) {
	restoreGlobals(t)
	setExporters(t, "none", "none", "none")
	instance := func() string {
		reader := sdkmetric.NewManualReader()
		providers, err := Init(t.Context(), Options{
			Config:        Config{ResourceAttributes: map[string]string{"deployment.environment.name": "test"}},
			Identity:      []attribute.KeyValue{conv.KagentRuntimeKey.String(conv.KagentRuntimeClaude)},
			Defaults:      []attribute.KeyValue{semconv.ServiceName("assistant")},
			MetricReaders: []sdkmetric.Reader{reader}, DeferMetrics: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = providers.Shutdown(context.Background()) })
		if providers.meter.Load() != nil {
			t.Fatal("DeferMetrics installed a meter provider before StartMetrics")
		}
		providers.StartMetrics()
		first := providers.meter.Load()
		providers.StartMetrics()
		if providers.meter.Load() != first {
			t.Fatal("a second StartMetrics replaced the meter provider")
		}
		var metrics metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &metrics); err != nil {
			t.Fatal(err)
		}
		for key, want := range map[attribute.Key]string{
			"deployment.environment.name": "test",
			conv.KagentRuntimeKey:         conv.KagentRuntimeClaude,
			semconv.ServiceNameKey:        "assistant",
		} {
			if value, ok := metrics.Resource.Set().Value(key); !ok || value.AsString() != want {
				t.Errorf("deferred metric resource %s = %q, want %q", key, value.AsString(), want)
			}
		}
		id, ok := metrics.Resource.Set().Value(semconv.ServiceInstanceIDKey)
		if !ok || id.AsString() == "" {
			t.Fatalf("resource %v has no service.instance.id", metrics.Resource)
		}
		return id.AsString()
	}
	if a, b := instance(), instance(); a == b {
		t.Fatalf("two processes share service.instance.id %q", a)
	}
}

func TestInitChecksTheDeferredMetricExporter(t *testing.T) {
	tests := []struct {
		name     string
		exporter string
		wantErr  bool
	}{
		{name: "bad exporter is reported at startup", exporter: "bogus", wantErr: true},
		{name: "good exporter is built and released", exporter: "console"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreGlobals(t)
			setExporters(t, "none", tt.exporter, "none")
			providers, err := Init(t.Context(), Options{DeferMetrics: true})
			if gotErr := err != nil && strings.Contains(err.Error(), "metrics"); gotErr != tt.wantErr {
				t.Fatalf("error = %v, want metric exporter error %v", err, tt.wantErr)
			}
			t.Cleanup(func() { _ = providers.Shutdown(context.Background()) })
			if providers.meter.Load() != nil {
				t.Fatal("the startup check installed a meter provider")
			}
		})
	}
}
