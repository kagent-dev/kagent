package logging

import (
	"context"
	"io"
	"log/slog"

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

func (h otlpHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return otlpHandler{h.Handler.WithAttrs(attrs), h.level}
}

func (h otlpHandler) WithGroup(name string) slog.Handler {
	return otlpHandler{h.Handler.WithGroup(name), h.level}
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
