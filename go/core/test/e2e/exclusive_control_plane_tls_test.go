package e2e_test

import (
	"context"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

// The suite installs the release default: the controller serves TLS beside its
// plaintext port, and runtimes use the plaintext control-plane URL. This test
// opts runtimes in the way an operator does after upgrading: it points
// controlPlaneUrl at the TLS listener.
// Exclusive: changing the URL rolls the controller.
// Sessions are created before the rollout; the harness cases then continue
// them in parallel.
// The API endpoint must survive pod replacement (NodePort or ingress).
func TestExclusiveControlPlaneTLSOptIn(t *testing.T) {
	target := interactionTarget(t)
	type pinnedSession struct {
		harness  testHarness
		fixture  *interactionFixture
		revision string
	}
	var sessions []pinnedSession
	for _, harness := range e2eHarnesses() {
		fixture := newInteractionFixture(t, harness, target, startInteractionMock(t))
		_, _, task := fixture.send(t, "What is 2+2?")
		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, "%s task failed: %s", harness.runtimeLabel, e2efixture.TaskText(task))
		assertActorSuspended(t, fixture)
		read, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		sessions = append(sessions, pinnedSession{harness: harness, fixture: fixture, revision: read.GetSession().GetPreparedRevision()})
	}

	updateControllerConfig(t, target, func(cfg *configv1.ControllerConfig) {
		cfg.RuntimeDefaults.ControlPlaneUrl = new(controlPlaneTLSURL(t, cfg))
	})

	for _, session := range sessions {
		t.Run(session.harness.runtimeLabel, func(t *testing.T) {
			t.Parallel()
			// The fixture's deadline started before the rollout.
			conversation := *session.fixture
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e", a2atype.SvcParamVersion, string(a2atype.Version)), 8*time.Minute)
			defer cancel()
			conversation.ctx = ctx

			// A revision for the HTTPS URL proves the controller is compiling
			// egress policy against it, not the URL the Session was built with.
			var available string
			require.NoError(t, wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
				current, err := conversation.sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: conversation.sessionID})
				if status.Code(err) == codes.Unavailable {
					// The rollout leaves the fixture's connection backing off.
					return false, nil
				}
				if err != nil {
					return false, err
				}
				available = current.GetSession().GetAvailableRevision()
				return available != "", nil
			}), "the HTTPS control-plane URL never produced a revision for the Session")
			require.NotEqual(t, session.revision, available)

			t.Run("Given a Session built on the plaintext control-plane URL, when a caller sends a turn after runtimes move to HTTPS, assert that the turn completes on the original revision", func(t *testing.T) {
				_, _, task := conversation.send(t, "What is 2+2?")

				require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, "task after the URL change failed: %s", e2efixture.TaskText(task))
				read, err := conversation.sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: conversation.sessionID})
				require.NoError(t, err)
				require.Equal(t, session.revision, read.GetSession().GetPreparedRevision())
			})

			t.Run("Given a Session built on the plaintext control-plane URL, when a caller upgrades it and sends a turn, assert that the turn completes on the HTTPS revision", func(t *testing.T) {
				upgraded := upgradeIdleSession(t, &conversation)
				require.Equal(t, available, upgraded.GetPreparedRevision())

				_, _, task := conversation.send(t, "What is 2+2?")

				require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, "task over the TLS listener failed: %s", e2efixture.TaskText(task))
			})
		})
	}
}

// controlPlaneTLSURL returns the HTTPS URL for the controller's TLS listener.
// The serving certificate covers only the Service name without the cluster
// domain, and the Service exposes the listener on the port it binds.
func controlPlaneTLSURL(t *testing.T, cfg *configv1.ControllerConfig) string {
	t.Helper()
	_, port, err := net.SplitHostPort(cfg.GetServer().GetTls().GetBindAddress())
	require.NoError(t, err, "the suite must install with the controller's TLS listener")
	current, err := url.Parse(cfg.GetRuntimeDefaults().GetControlPlaneUrl())
	require.NoError(t, err)
	require.Equal(t, "http", current.Scheme, "the suite must install with a plaintext control-plane URL")
	host := strings.TrimSuffix(current.Hostname(), "."+cfg.GetRuntimeDefaults().GetClusterDomain())
	require.True(t, strings.HasSuffix(host, ".svc"), "control-plane host %q is not a Service name", host)
	return "https://" + net.JoinHostPort(host, port)
}
