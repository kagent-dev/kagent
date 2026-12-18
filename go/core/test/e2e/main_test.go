package e2e_test

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

var suiteTraceReceiver *otlpTraceReceiver
var suiteKubeScheme = runtime.NewScheme()

func TestMain(m *testing.M) {
	ctrl.SetLogger(logging.AsLogr(slog.Default()))
	schemeBuilder := runtime.SchemeBuilder{corev1.AddToScheme, discoveryv1.AddToScheme, appsv1.AddToScheme, coordinationv1.AddToScheme, v1alpha3.AddToScheme}
	if err := schemeBuilder.AddToScheme(suiteKubeScheme); err != nil {
		fmt.Fprintf(os.Stderr, "register Kubernetes APIs: %v\n", err)
		os.Exit(1)
	}
	// The suite runs against a cluster only when the controller URL is set;
	// TestSuitePartition, for one, runs without it.
	if kagentenv.E2EAPIURL.Get() != "" {
		suiteTokenExchangeCA, errSuiteTokenExchangeCA = prepareTokenExchangeCA(context.Background())
	}
	address := kagentenv.E2EOTLPListenAddress.Get()
	if address == "" {
		os.Exit(m.Run())
	}
	// Tracing is enabled on every CI runtime, so the receiver must outlive
	// individual tests, including the sequential controller restart test.
	listener, err := net.Listen("tcp", address)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen for OTLP traces on %s: %v\n", address, err)
		os.Exit(1)
	}
	receiver, stop := serveOTLPTraceReceiver(listener)
	suiteTraceReceiver = receiver
	code := m.Run()
	if target := kagentenv.E2ELiveCheckEndpoint.Get(); target != "" {
		if err := receiver.replay(context.Background(), target); err != nil {
			fmt.Fprintf(os.Stderr, "replay OTLP traces to %s: %v\n", target, err)
		}
	}
	if err := stop(); err != nil {
		fmt.Fprintf(os.Stderr, "serve OTLP traces: %v\n", err)
		code = 1
	}
	os.Exit(code)
}
