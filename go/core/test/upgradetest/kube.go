package upgradetest

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// ponytail: the controller names are fixed; make them Product inputs when a
// product installs the controller under other names.
const (
	namespace           = e2efixture.Namespace
	controllerName      = "kagent-controller"
	controllerContainer = "controller"
	controllerAPIPort   = 8083
)

// run runs a command with stdin and returns its stdout. It fails the test on
// error, with stdout and stderr.
func run(t *testing.T, timeout time.Duration, stdin string, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), "%s %s:\n%s%s", name, strings.Join(redact(args), " "), stdout.String(), stderr.String())
	return stdout.String()
}

// redact hides psql password variables.
func redact(args []string) []string {
	redacted := slices.Clone(args)
	for i, arg := range redacted {
		if name, _, ok := strings.Cut(arg, "_password="); ok {
			redacted[i] = name + "_password=<redacted>"
		}
	}
	return redacted
}

func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, 5*time.Minute, "", "kubectl", args...)
}

// waitForController waits until every controller replica runs the current
// spec and no replaced controller pod is still terminating. Rollout status
// returns before the old pods stop serving.
func waitForController(t *testing.T, labels map[string]string) {
	t.Helper()
	kubectl(t, "rollout", "status", "deployment/"+controllerName, "-n", namespace, "--timeout=5m")
	kube := e2efixture.KubeClient(t)
	err := wait.PollUntilContextTimeout(t.Context(), time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		pods := &corev1.PodList{}
		if err := kube.List(ctx, pods, ctrlclient.InNamespace(namespace), ctrlclient.MatchingLabels(labels)); err != nil {
			return false, err
		}
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp != nil {
				return false, nil
			}
		}
		return true, nil
	})
	require.NoError(t, err, "replaced controller pods did not terminate")
}

// recordControllerRestarts raises each controller pod's entry in seen to its
// current restart count.
func recordControllerRestarts(ctx context.Context, kube ctrlclient.Client, labels map[string]string, seen map[string]int32) error {
	pods := &corev1.PodList{}
	if err := kube.List(ctx, pods, ctrlclient.InNamespace(namespace), ctrlclient.MatchingLabels(labels)); err != nil {
		return err
	}
	for _, pod := range pods.Items {
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == controllerContainer {
				seen[pod.Name] = max(seen[pod.Name], status.RestartCount)
			}
		}
	}
	return nil
}

// watchControllerRestarts records the restart count of every controller pod,
// including pods that a rollout deletes later, until the returned function
// runs. That function returns each pod's restarts during the watch: restarts
// before it, such as during the install, do not count. It fails if a pod list
// failed, because pods deleted during a failed list are not recorded.
//
// ponytail: it polls every 2 seconds, so it misses a pod that restarts and is
// deleted between two polls. Watch pods if that gap matters.
func watchControllerRestarts(t *testing.T, kube ctrlclient.Client, labels map[string]string) func() map[string]int32 {
	t.Helper()
	before := map[string]int32{}
	require.NoError(t, recordControllerRestarts(t.Context(), kube, labels, before))
	seen := map[string]int32{}
	// The probe calls the function from one goroutine, and finish waits for it.
	watch := startProbe(t.Context(), 2*time.Second, 10*time.Second, func(ctx context.Context) error {
		return recordControllerRestarts(ctx, kube, labels, seen)
	})
	return func() map[string]int32 {
		_, failures := watch.finish()
		require.Empty(t, failures, "the restart watch could not list controller pods:\n%s", strings.Join(failures, "\n"))
		require.NoError(t, recordControllerRestarts(t.Context(), kube, labels, seen))
		return restartsSince(before, seen)
	}
}

// restartsSince returns each pod's restarts in seen beyond its count in before.
func restartsSince(before, seen map[string]int32) map[string]int32 {
	restarts := make(map[string]int32, len(seen))
	for pod, count := range seen {
		restarts[pod] = count - before[pod]
	}
	return restarts
}

// waitForWorkers waits until every pod of the WorkerPool runs image and is ready.
func waitForWorkers(t *testing.T, kube ctrlclient.Client, pool, image string) {
	t.Helper()
	var images []string
	err := wait.PollUntilContextTimeout(t.Context(), 2*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		pods := &corev1.PodList{}
		if err := kube.List(ctx, pods, ctrlclient.InNamespace(namespace), ctrlclient.MatchingLabels{"ate.dev/worker-pool": pool}); err != nil {
			return false, err
		}
		images = nil
		for _, pod := range pods.Items {
			for _, status := range pod.Status.ContainerStatuses {
				images = append(images, pod.Name+"="+status.Image)
			}
		}
		return workersReady(pods.Items, image), nil
	})
	require.NoError(t, err, "WorkerPool %s pods do not all run %s; last images: %v", pool, image, images)
}

// workersReady reports whether there is a pod and every pod is not being
// deleted and has a ready status on image for each container in its spec. A
// Pending pod has no container statuses, so it is not ready.
func workersReady(pods []corev1.Pod, image string) bool {
	if len(pods) == 0 {
		return false
	}
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil {
			return false
		}
		for _, container := range pod.Spec.Containers {
			i := slices.IndexFunc(pod.Status.ContainerStatuses, func(status corev1.ContainerStatus) bool { return status.Name == container.Name })
			if i < 0 || !pod.Status.ContainerStatuses[i].Ready || pod.Status.ContainerStatuses[i].Image != image {
				return false
			}
		}
	}
	return true
}

// controllerTarget returns the gRPC target of the controller LoadBalancer
// Service. KAGENT_E2E_API_URL overrides it, for hosts that cannot reach the
// LoadBalancer address. A port-forward cannot replace it: the probe must reach
// old and new controller pods during the rollout.
func controllerTarget(t *testing.T, kube ctrlclient.Client) string {
	t.Helper()
	if raw := kagentenv.E2EAPIURL.Get(); raw != "" {
		parsed, err := url.Parse(raw)
		require.NoError(t, err, "parse %s", kagentenv.E2EAPIURL.Name())
		return parsed.Host
	}
	var address string
	err := wait.PollUntilContextTimeout(t.Context(), 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		service := &corev1.Service{}
		if err := kube.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: controllerName}, service); err != nil {
			return false, ctrlclient.IgnoreNotFound(err)
		}
		for _, ingress := range service.Status.LoadBalancer.Ingress {
			address = ingress.IP
			if address == "" {
				address = ingress.Hostname
			}
			if address != "" {
				return true, nil
			}
		}
		return false, nil
	})
	require.NoError(t, err, "controller Service has no LoadBalancer address; install it with controller.service.type=LoadBalancer")
	return net.JoinHostPort(address, strconv.Itoa(controllerAPIPort))
}

// defaultControllerLabels select the controller pods of the kagent chart.
var defaultControllerLabels = map[string]string{"app.kubernetes.io/name": "kagent", "app.kubernetes.io/component": "controller"}

var forwardingPortRE = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+)`)

// portForward forwards a local port to a Service port until cleanup and
// returns the local port.
func portForward(t *testing.T, serviceNamespace, service string, remotePort int) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "kubectl", "port-forward", "-n", serviceNamespace, "svc/"+service, fmt.Sprintf(":%d", remotePort))
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err, "pipe port-forward stdout")
	require.NoError(t, cmd.Start(), "start port-forward")
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	ports := make(chan int, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if match := forwardingPortRE.FindStringSubmatch(scanner.Text()); match != nil {
				if port, err := strconv.Atoi(match[1]); err == nil {
					select {
					case ports <- port:
					default:
					}
				}
			}
		}
	}()
	select {
	case port := <-ports:
		return port
	case <-time.After(30 * time.Second):
		t.Fatalf("port-forward to svc/%s did not become ready", service)
		return 0
	}
}

// controllerPods returns the names of the controller pods.
func controllerPods(t *testing.T, kube ctrlclient.Client, labels map[string]string) []string {
	t.Helper()
	pods := &corev1.PodList{}
	require.NoError(t, kube.List(t.Context(), pods, ctrlclient.InNamespace(namespace), ctrlclient.MatchingLabels(labels)))
	names := make([]string, 0, len(pods.Items))
	for _, pod := range pods.Items {
		names = append(names, pod.Name)
	}
	return names
}
