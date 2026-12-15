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
)

// Exclusive: changing the control-plane URL rolls the controller.
// Sessions are created before the single rollout; the harness subtests then
// continue them in parallel on the revision they were built with.
// The API endpoint must survive pod replacement (NodePort or ingress).
func TestExclusiveControlPlaneURLChange(t *testing.T) {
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
		require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, "%s task failed: %s", harness.runtimeLabel, taskText(task))
		assertActorSuspended(t, fixture)
		read, err := fixture.sessions.GetSession(fixture.ctx, &apiv1.GetSessionRequest{SessionId: fixture.sessionID})
		require.NoError(t, err)
		sessions = append(sessions, pinnedSession{harness: harness, fixture: fixture, revision: read.GetSession().GetPreparedRevision()})
	}

	updateControllerConfig(t, target, func(cfg *configv1.ControllerConfig) {
		cfg.RuntimeDefaults.ControlPlaneUrl = new(alternateControlPlaneURL(t, cfg))
	})

	for _, session := range sessions {
		t.Run("Given a "+session.harness.runtimeLabel+" Session built before the control-plane URL changed, when a caller sends a turn without upgrading it, assert that the turn completes on the original revision", func(t *testing.T) {
			t.Parallel()
			// The fixture's deadline started before the rollout.
			conversation := *session.fixture
			ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "e2e", a2atype.SvcParamVersion, string(a2atype.Version)), 6*time.Minute)
			defer cancel()
			conversation.ctx = ctx

			// A revision for the new URL proves the controller is compiling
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
			}), "the new control-plane URL never produced a revision for the Session")
			require.NotEqual(t, session.revision, available)

			_, _, task := conversation.send(t, "What is 2+2?")

			require.Equal(t, a2atype.TaskStateCompleted, task.Status.State, "task after the URL change failed: %s", taskText(task))
			read, err := conversation.sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: conversation.sessionID})
			require.NoError(t, err)
			require.Equal(t, session.revision, read.GetSession().GetPreparedRevision())
		})
	}
}

// alternateControlPlaneURL returns another URL that reaches the same controller
// over plaintext: the Service name with the cluster domain added or removed. A
// TLS URL moves to the plaintext port, because the serving certificate covers
// only the name without the cluster domain.
func alternateControlPlaneURL(t *testing.T, cfg *configv1.ControllerConfig) string {
	t.Helper()
	current, err := url.Parse(cfg.GetRuntimeDefaults().GetControlPlaneUrl())
	require.NoError(t, err)
	suffix := "." + cfg.GetRuntimeDefaults().GetClusterDomain()
	host, port := current.Hostname(), current.Port()
	if short, qualified := strings.CutSuffix(host, suffix); qualified {
		host = short
	} else {
		host += suffix
	}
	if current.Scheme == "https" {
		_, port, err = net.SplitHostPort(cfg.GetServer().GetBindAddress())
		require.NoError(t, err)
	}
	return "http://" + net.JoinHostPort(host, port)
}
