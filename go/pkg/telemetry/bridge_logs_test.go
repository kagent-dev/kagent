package telemetry

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/kagent-dev/kagent/go/pkg/logging"
)

func TestLogBridge(t *testing.T) {
	t.Run("Given Init with a logs exporter and BridgeLogs, when the SDK reports an export failure, assert that the error is written to stdout but not exported", func(t *testing.T) {
		collector := newLogCollector(t)
		providers := initWithLogs(t, Config{Logs: collector.config(), BridgeLogs: true})
		var stdout bytes.Buffer
		logger, err := logging.New(&stdout, "info", logging.WithOTLP(providers.LogsBridged()))
		if err != nil {
			t.Fatal(err)
		}
		previous := slog.Default()
		slog.SetDefault(logger)
		t.Cleanup(func() { slog.SetDefault(previous) })

		logger.Info("session started")
		otel.Handle(errors.New("export failed"))
		if err := providers.ForceFlush(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := collector.bodies(); len(got) != 1 || got[0] != "session started" {
			t.Errorf("exported bodies = %q, want only the ordinary record", got)
		}
		if !bytes.Contains(stdout.Bytes(), []byte(`"msg":"opentelemetry","error":"export failed"`)) {
			t.Errorf("stdout lacks the SDK error: %s", stdout.String())
		}
	})

	t.Run("Given a telemetry config, when Init runs, assert that LogsBridged is true only with BridgeLogs and a logs exporter", func(t *testing.T) {
		scenarios := []struct {
			name       string
			bridgeLogs bool
			logs       bool
			want       bool
		}{
			{"BridgeLogs with a logs exporter", true, true, true},
			{"BridgeLogs without a logs exporter", true, false, false},
			{"a logs exporter without BridgeLogs", false, true, false},
		}
		for _, scenario := range scenarios {
			t.Run(scenario.name, func(t *testing.T) {
				cfg := Config{BridgeLogs: scenario.bridgeLogs}
				if scenario.logs {
					cfg.Logs = newLogCollector(t).config()
				}
				if got := initWithLogs(t, cfg).LogsBridged(); got != scenario.want {
					t.Errorf("LogsBridged = %v, want %v", got, scenario.want)
				}
			})
		}
	})
}

func initWithLogs(t *testing.T, cfg Config) *Providers {
	t.Helper()
	restoreGlobals(t)
	providers, err := Init(t.Context(), Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = providers.Shutdown(t.Context()) })
	return providers
}

type logCollector struct {
	server  *httptest.Server
	mu      sync.Mutex
	records []string
}

// newLogCollector accepts OTLP/HTTP log exports and keeps each record body.
func newLogCollector(t *testing.T) *logCollector {
	t.Helper()
	c := &logCollector{}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			reader, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body = reader
		}
		data, err := io.ReadAll(body)
		var request collogs.ExportLogsServiceRequest
		if err == nil {
			err = proto.Unmarshal(data, &request)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		for _, resource := range request.GetResourceLogs() {
			for _, scope := range resource.GetScopeLogs() {
				for _, record := range scope.GetLogRecords() {
					c.records = append(c.records, record.GetBody().GetStringValue())
				}
			}
		}
		c.mu.Unlock()
		response, _ := proto.Marshal(&collogs.ExportLogsServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(response)
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *logCollector) config() *OTLPConfig {
	return &OTLPConfig{Endpoint: c.server.URL + "/v1/logs", Protocol: "http/protobuf"}
}

func (c *logCollector) bodies() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.records...)
}
