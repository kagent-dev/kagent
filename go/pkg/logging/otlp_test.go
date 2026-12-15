package logging

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"k8s.io/apimachinery/pkg/types"
)

var (
	loggedAt   = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	traceID, _ = trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _  = trace.SpanIDFromHex("00f067aa0ba902b7")
)

const stdoutInSpan = `{"time":"2026-12-11T10:00:00Z","level":"INFO","msg":"session started","component":"test","session_id":"s-1","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7","trace_flags":"01"}` + "\n"

func TestOTLPBridge(t *testing.T) {
	t.Run("Given the bridge is off, when a record is logged in a span, assert that stdout is unchanged and nothing is exported", func(t *testing.T) {
		for name, opts := range map[string][]Option{"default": nil, "WithOTLP(false)": {WithOTLP(false)}} {
			t.Run(name, func(t *testing.T) {
				newBridgeFixture(t).
					GivenLogger("info", opts...).
					WhenLogged(inSpan(), slog.LevelInfo, "session started", "session_id", "s-1").
					AssertThatStdoutIs(stdoutInSpan).
					AssertThatExportedCount(0)
			})
		}
	})

	t.Run("Given the bridge is on, when a record is logged in a span, assert that stdout is unchanged", func(t *testing.T) {
		newBridgeFixture(t).
			GivenLogger("info", WithOTLP(true)).
			WhenLogged(inSpan(), slog.LevelInfo, "session started", "session_id", "s-1").
			AssertThatStdoutIs(stdoutInSpan)
	})

	t.Run("Given the bridge is on, when records are logged in a span, assert that each export carries severity, timestamp, trace context, body and attributes", func(t *testing.T) {
		scenarios := []struct {
			level    slog.Level
			severity otellog.Severity
			text     string
		}{
			{slog.LevelDebug, 5, "DEBUG"},
			{slog.LevelInfo, 9, "INFO"},
			{slog.LevelWarn, 13, "WARN"},
			{slog.LevelError, 17, "ERROR"},
		}
		for _, scenario := range scenarios {
			t.Run(scenario.text, func(t *testing.T) {
				record := newBridgeFixture(t).
					GivenLogger("debug", WithOTLP(true)).
					WhenLogged(inSpan(), scenario.level, "session started", "session_id", "s-1").
					AssertThatExportedCount(1)[0]
				if record.Severity() != scenario.severity || record.SeverityText() != scenario.text {
					t.Errorf("severity = %d %q, want %d %q", record.Severity(), record.SeverityText(), scenario.severity, scenario.text)
				}
				if !record.Timestamp().Equal(loggedAt) {
					t.Errorf("timestamp = %v, want %v", record.Timestamp(), loggedAt)
				}
				if record.TraceID() != traceID || record.SpanID() != spanID {
					t.Errorf("trace context = %s/%s, want %s/%s", record.TraceID(), record.SpanID(), traceID, spanID)
				}
				if record.Body().AsString() != "session started" {
					t.Errorf("body = %q", record.Body().AsString())
				}
				attributes := map[string]string{}
				record.WalkAttributes(func(kv attribute.KeyValue) bool {
					attributes[string(kv.Key)] = kv.Value.AsString()
					return true
				})
				want := map[string]string{"component": "test", "session_id": "s-1"}
				if len(attributes) != len(want) || attributes["component"] != "test" || attributes["session_id"] != "s-1" {
					t.Errorf("attributes = %v, want %v", attributes, want)
				}
				if got := record.InstrumentationScope(); got.Name != scope || got.SchemaURL != semconv.SchemaURL {
					t.Errorf("scope = %q %q", got.Name, got.SchemaURL)
				}
			})
		}
	})

	t.Run("Given the bridge is on, when a record carries named string IDs, assert that the exported attributes carry the ID values", func(t *testing.T) {
		fixture := newBridgeFixture(t).GivenLogger("info", WithOTLP(true))
		fixture.logger = fixture.logger.With("reconcileID", types.UID("1a7cd541-b625-438f-b9b1-1723bcab31ab"))
		record := fixture.
			WhenLogged(context.Background(), slog.LevelInfo, "task failed", "task_id", a2atype.TaskID("01a279e4-4c78-7595-93ca-1ff0127375a4")).
			AssertThatExportedCount(1)[0]
		attributes := map[string]string{}
		record.WalkAttributes(func(kv attribute.KeyValue) bool {
			attributes[string(kv.Key)] = kv.Value.AsString()
			return true
		})
		want := map[string]string{
			"component":   "test",
			"task_id":     "01a279e4-4c78-7595-93ca-1ff0127375a4",
			"reconcileID": "1a7cd541-b625-438f-b9b1-1723bcab31ab",
		}
		for key, value := range want {
			if attributes[key] != value {
				t.Errorf("%s = %q, want %q", key, attributes[key], value)
			}
		}
	})

	t.Run("Given the bridge is on at warn, when an info and a warn record are logged, assert that only the warn record is written and exported", func(t *testing.T) {
		fixture := newBridgeFixture(t).
			GivenLogger("warn", WithOTLP(true)).
			WhenLogged(context.Background(), slog.LevelInfo, "hidden").
			WhenLogged(context.Background(), slog.LevelWarn, "visible")
		if record := fixture.AssertThatExportedCount(1)[0]; record.Body().AsString() != "visible" {
			t.Errorf("exported %q, want visible", record.Body().AsString())
		}
		if bytes.Contains(fixture.stdout.Bytes(), []byte("hidden")) {
			t.Errorf("stdout has the info record: %s", fixture.stdout.String())
		}
	})

	t.Run("Given the bridge is on, when a record is logged with LocalOnly, assert that it is written but not exported", func(t *testing.T) {
		fixture := newBridgeFixture(t).
			GivenLogger("info", WithOTLP(true)).
			WhenLogged(LocalOnly(context.Background()), slog.LevelError, "opentelemetry")
		fixture.AssertThatExportedCount(0)
		if !bytes.Contains(fixture.stdout.Bytes(), []byte(`"msg":"opentelemetry"`)) {
			t.Errorf("stdout lacks the record: %s", fixture.stdout.String())
		}
	})
}

type bridgeFixture struct {
	t        *testing.T
	stdout   bytes.Buffer
	exporter *memoryExporter
	logger   *slog.Logger
}

// newBridgeFixture installs a global LoggerProvider that exports each record at once.
func newBridgeFixture(t *testing.T) *bridgeFixture {
	t.Helper()
	exporter := &memoryExporter{}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exporter)))
	previous := otel.GetLoggerProvider()
	otel.SetLoggerProvider(provider)
	t.Cleanup(func() {
		otel.SetLoggerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})
	return &bridgeFixture{t: t, exporter: exporter}
}

func (f *bridgeFixture) GivenLogger(level string, opts ...Option) *bridgeFixture {
	f.t.Helper()
	logger, err := New(&f.stdout, level, opts...)
	if err != nil {
		f.t.Fatal(err)
	}
	f.logger = logger.With("component", "test")
	return f
}

// WhenLogged logs as slog.Logger does, with a fixed time.
func (f *bridgeFixture) WhenLogged(ctx context.Context, level slog.Level, msg string, args ...any) *bridgeFixture {
	f.t.Helper()
	handler := f.logger.Handler()
	if !handler.Enabled(ctx, level) {
		return f
	}
	record := slog.NewRecord(loggedAt, level, msg, 0)
	record.Add(args...)
	if err := handler.Handle(ctx, record); err != nil {
		f.t.Fatal(err)
	}
	return f
}

func (f *bridgeFixture) AssertThatStdoutIs(want string) *bridgeFixture {
	f.t.Helper()
	if got := f.stdout.String(); got != want {
		f.t.Errorf("stdout:\n got %s\nwant %s", got, want)
	}
	return f
}

func (f *bridgeFixture) AssertThatExportedCount(want int) []sdklog.Record {
	f.t.Helper()
	records := f.exporter.exported()
	if len(records) != want {
		f.t.Fatalf("exported %d records, want %d", len(records), want)
	}
	return records
}

func inSpan() context.Context {
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))
}

type memoryExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *memoryExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, record := range records {
		e.records = append(e.records, record.Clone())
	}
	return nil
}

func (e *memoryExporter) exported() []sdklog.Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]sdklog.Record(nil), e.records...)
}

func (e *memoryExporter) Shutdown(context.Context) error   { return nil }
func (e *memoryExporter) ForceFlush(context.Context) error { return nil }
