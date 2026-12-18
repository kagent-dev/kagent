package e2e_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/kagent-dev/kagent/go/pkg/telemetry"
)

// Exclusive: it replaces the process-global OpenTelemetry tracer provider.
func TestExclusiveOTLPTraceReceiverFlush(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	receiver, stop := serveOTLPTraceReceiver(listener)
	t.Cleanup(func() { require.NoError(t, stop()) })
	previous := otel.GetTracerProvider()
	providers, err := telemetry.Init(t.Context(), telemetry.Options{Config: telemetry.Config{Traces: &telemetry.OTLPConfig{Endpoint: "http://" + listener.Addr().String(), Protocol: "grpc"}}})
	require.NoError(t, err)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.NoError(t, providers.Shutdown(ctx))
	})
	_, span := otel.Tracer("receiver-test").Start(t.Context(), "response")
	span.End()
	require.NoError(t, providers.ForceFlush(t.Context()))
	traceID := span.SpanContext().TraceID()
	require.Len(t, receiver.selectSpans(traceID[:], "", "receiver-test", "response", nil), 1)
}
