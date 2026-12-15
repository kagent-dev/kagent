package logging

import (
	"context"
	"io"
	"log/slog"
	"reflect"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/kagent-dev/kagent/go/pkg/logging"

// Option configures New.
type Option func(*options)

type options struct{ otlp bool }

// WithOTLP also sends each record to the global OpenTelemetry LoggerProvider.
// Records written before that provider is set only go to w.
func WithOTLP(enabled bool) Option {
	return func(o *options) { o.otlp = enabled }
}

// New returns a JSON logger at the requested level.
func New(w io.Writer, level string, opts ...Option) (*slog.Logger, error) {
	var parsed slog.Level
	if err := parsed.UnmarshalText([]byte(level)); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	var handler slog.Handler = traceHandler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: parsed})}
	if o.otlp {
		handler = slog.NewMultiHandler(handler, otlpHandler{
			Handler: otelslog.NewHandler(scope, otelslog.WithSchemaURL(semconv.SchemaURL)),
			level:   parsed,
		})
	}
	return slog.New(handler), nil
}

type localOnlyKey struct{}

// LocalOnly marks ctx so records logged with it are never sent over OTLP.
// The OpenTelemetry error handler uses it, so an export failure is not exported again.
func LocalOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, localOnlyKey{}, true)
}

// otlpHandler applies the stdout level and skips records marked LocalOnly.
// The OTLP record carries the trace context itself, so it skips traceHandler.
type otlpHandler struct {
	slog.Handler
	level slog.Level
}

func (h otlpHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level < h.level || ctx.Value(localOnlyKey{}) != nil {
		return false
	}
	return h.Handler.Enabled(ctx, level)
}

func (h otlpHandler) Handle(ctx context.Context, record slog.Record) error {
	normalized := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		normalized.AddAttrs(normalizeAttr(attr))
		return true
	})
	return h.Handler.Handle(ctx, normalized)
}

func (h otlpHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	normalized := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		normalized[i] = normalizeAttr(attr)
	}
	return otlpHandler{h.Handler.WithAttrs(normalized), h.level}
}

func (h otlpHandler) WithGroup(name string) slog.Handler {
	return otlpHandler{h.Handler.WithGroup(name), h.level}
}

// normalizeAttr converts named scalar values to their underlying slog kinds.
// The otelslog bridge matches only builtin types on KindAny values and
// otherwise renders them as "unhandled: (Type) value".
func normalizeAttr(attr slog.Attr) slog.Attr {
	attr.Value = normalizeValue(attr.Value)
	return attr
}

func normalizeValue(value slog.Value) slog.Value {
	switch value.Kind() {
	case slog.KindAny:
		any := value.Any()
		if any == nil {
			return value
		}
		if _, ok := any.(error); ok {
			return value
		}
		if _, ok := any.(slog.LogValuer); ok {
			return value
		}
		reflected := reflect.ValueOf(any)
		switch reflected.Kind() {
		case reflect.String:
			return slog.StringValue(reflected.String())
		case reflect.Bool:
			return slog.BoolValue(reflected.Bool())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return slog.Int64Value(reflected.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			return slog.Uint64Value(reflected.Uint())
		case reflect.Float32, reflect.Float64:
			return slog.Float64Value(reflected.Float())
		}
		return value
	case slog.KindGroup:
		attrs := value.Group()
		normalized := make([]slog.Attr, len(attrs))
		for i, attr := range attrs {
			normalized[i] = normalizeAttr(attr)
		}
		return slog.GroupValue(normalized...)
	default:
		return value
	}
}

// traceHandler adds the trace context of the record's span, using the field
// names OpenTelemetry defines for logs that are not sent over OTLP.
type traceHandler struct{ slog.Handler }

func (h traceHandler) Handle(ctx context.Context, record slog.Record) error {
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		record.AddAttrs(
			slog.String("trace_id", spanContext.TraceID().String()),
			slog.String("span_id", spanContext.SpanID().String()),
			slog.String("trace_flags", spanContext.TraceFlags().String()),
		)
	}
	return h.Handler.Handle(ctx, record)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{h.Handler.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.Handler.WithGroup(name)}
}

// IntoContext stores logger in the logr context slot used by controller-runtime.
func IntoContext(ctx context.Context, logger *slog.Logger) context.Context {
	return logr.NewContext(ctx, logr.FromSlogHandler(logger.Handler()))
}

// FromContext returns the controller-runtime logger carried by ctx, or the
// process default when ctx has no logger.
func FromContext(ctx context.Context) *slog.Logger {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return slog.Default()
	}
	return slog.New(logr.ToSlogHandler(logger))
}

// AsLogr adapts logger for dependencies which still require logr.
func AsLogr(logger *slog.Logger) logr.Logger {
	return logr.FromSlogHandler(logger.Handler())
}
