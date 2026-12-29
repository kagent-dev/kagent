// Package e2efixture creates the agents, Sessions, Sandboxes, and mock servers
// that end-to-end tests use against an installed kagent controller. The e2e
// suite and the upgrade scenario share it.
package e2efixture

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
)

// Namespace holds every fixture resource.
const Namespace = "kagent"

// UserID is the caller identity that fixtures send to the controller API.
const UserID = "e2e"

// Scheme registers the Kubernetes APIs that fixtures read and write.
var Scheme = runtime.NewScheme()

func init() {
	builder := runtime.SchemeBuilder{corev1.AddToScheme, discoveryv1.AddToScheme, appsv1.AddToScheme, coordinationv1.AddToScheme, v1alpha3.AddToScheme}
	if err := builder.AddToScheme(Scheme); err != nil {
		panic(fmt.Sprintf("register Kubernetes APIs: %v", err))
	}
}

// KubeClient returns a client for the current kubeconfig context.
func KubeClient(t *testing.T) ctrlclient.Client {
	t.Helper()
	cfg, err := config.GetConfig()
	require.NoError(t, err, "load Kubernetes config")
	kube, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: Scheme})
	require.NoError(t, err, "create Kubernetes client")
	return kube
}

// Conn connects to the controller gRPC API at target and waits until it
// serves. options follow the insecure transport credentials.
func Conn(t *testing.T, target string, options ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(target, append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, options...)...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, WaitForControllerAPI(t.Context(), conn), "controller API %s did not become reachable", target)
	return conn
}

// WaitForControllerPodsTerminated waits until no controller pod is
// terminating. A deleted controller pod keeps serving and running its workers
// through its preStop sleep, and Deployment status stops counting it once it
// starts terminating. A test that restarts or scales down the controller waits
// here so the old pod does not do work meant for its replacement, and its
// shutdown does not cancel work that a later test waits for.
func WaitForControllerPodsTerminated(ctx context.Context, t *testing.T, kube ctrlclient.Client) {
	t.Helper()
	require.NoError(t, wait.PollUntilContextTimeout(ctx, time.Second, 4*time.Minute, true, func(ctx context.Context) (bool, error) {
		pods := &corev1.PodList{}
		if err := kube.List(ctx, pods, ctrlclient.InNamespace(Namespace), ctrlclient.MatchingLabels{"app.kubernetes.io/component": "controller"}); err != nil {
			return false, err
		}
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp != nil {
				return false, nil
			}
		}
		return true, nil
	}), "a deleted controller pod did not terminate")
}

// WaitForControllerAPI waits up to one minute for the controller health check
// to report SERVING.
func WaitForControllerAPI(ctx context.Context, conn *grpc.ClientConn) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	// NewClient connects lazily. A fresh connection can time out while Service
	// routing settles after a controller rollout, even if a previous probe passed.
	// Wait only on this read-only probe; mutations keep their normal retry contract.
	response, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{}, grpc.WaitForReady(true))
	if err != nil {
		return err
	}
	if response.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		return fmt.Errorf("controller gRPC health is %s", response.GetStatus())
	}
	return nil
}
