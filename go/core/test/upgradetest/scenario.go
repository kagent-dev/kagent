package upgradetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	a2atype "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/kagent-dev/mockmcp"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	kagentsetup "github.com/kagent-dev/kagent/go/core/pkg/postgressetup"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

const (
	mcpAudience   = "upgrade-mcp"
	workerPool    = "kagent-default"
	sandboxFile   = "upgrade.txt"
	cleanSchema   = "upgrade_clean_install"
	probeInterval = 200 * time.Millisecond
	probeSettle   = 15 * time.Second
	// probeTimeout covers about ten seconds of connection retries and the
	// request.
	probeTimeout = 15 * time.Second
	// maxProbeRedial bounds the total time the probe spends redialing
	// connections in one upgrade, so an outage that users would notice fails
	// the scenario. The chart's controller preStop sleep fixes the refused
	// connections, but the pods an upgrade replaces come from the release it
	// upgrades from.
	// TODO(remove-legacy): remove the probe retry once every upgrade leg starts
	// from a release with the controller preStop sleep; removable in release
	// v1.2.x if the fix is backported to v1.1.x.
	maxProbeRedial  = 15 * time.Second
	turnTimeout     = 5 * time.Minute
	sandboxLifetime = 12 * time.Hour
)

// Run runs the scenario. It stops at the first failed step, because each step
// depends on the state the previous steps left.
func Run(t *testing.T, product Product) {
	// controller-runtime clients log a stack trace when no logger is set.
	ctrl.SetLogger(logging.AsLogr(slog.Default()))
	t.Logf("upgrade scenario: %s -> release under test", product.FromVersion)
	s := &scenario{t: t, product: product, labels: product.ControllerLabels}
	if s.labels == nil {
		s.labels = defaultControllerLabels
	}

	s.step(1, "deploy PostgreSQL and install the previous release")
	db := deployDatabase(t, product.DatabaseSetup)
	product.Install(t)
	waitForController(t, s.labels)
	kube := e2efixture.KubeClient(t)
	require.GreaterOrEqual(t, len(controllerPods(t, kube, s.labels)), 2, "install the previous release with two controller replicas, so old and new controllers overlap during the rollout")
	target := controllerTarget(t, kube)
	s.cluster = &Cluster{Kube: kube, Conn: e2efixture.Conn(t, target, product.DialOptions...)}
	migrate := newMigrator(t, product.CLI, db.ownerURL(t))

	s.step(2, "create MCP agents on the kagent, Claude, and Codex Harnesses")
	mcpURL, mcp := e2efixture.StartMCPMock(t)
	s.mcp = mcp
	agents := map[e2efixture.Runtime]e2efixture.CreatedMCPAgent{}
	for _, agent := range []struct {
		runtime  e2efixture.Runtime
		approval bool
	}{{e2efixture.RuntimeKagent, false}, {e2efixture.RuntimeClaude, true}, {e2efixture.RuntimeCodex, false}} {
		agents[agent.runtime] = e2efixture.CreateMCPAgent(t, kube, e2efixture.MCPAgent{
			Runtime: agent.runtime, Harness: string(agent.runtime) + "-default", RequireApproval: agent.approval, RepeatTurns: true,
			Server: &v1alpha3.RemoteMCPServer{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "upgrade-mcp-", Namespace: namespace},
				Spec: v1alpha3.RemoteMCPServerSpec{
					Protocol: v1alpha3.RemoteMCPServerProtocolStreamableHttp, URL: mcpURL,
					ActorJWT: &v1alpha3.ActorJWT{Audiences: []string{mcpAudience}, ExpirationSeconds: new(int64(600))},
				},
			},
		})
	}
	// No Harness pins the previous default runtime image yet. Add one
	// when the contract for a pinned image across an upgrade is decided.

	s.step(3, "start Sessions: one completed, one waiting for tool approval, one with no turn")
	completed := s.newConversation(agents[e2efixture.RuntimeKagent], false)
	s.turn(completed)
	waiting := s.newConversation(agents[e2efixture.RuntimeClaude], true)
	s.startWaiting(waiting)
	idle := s.newConversation(agents[e2efixture.RuntimeCodex], false)
	// Settlement suspends the Actor of a finished or waiting turn. The idle
	// Session's Actor was created suspended and has never run. An Actor runs
	// only during a turn, so none is running when the upgrade starts.
	s.waitForActor(completed, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
	s.waitForActor(waiting, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
	s.waitForActor(idle, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
	conversations := []*conversation{completed, waiting, idle}

	s.step(4, "create two Sandboxes, write a file in each, and suspend one")
	ctx := s.ctx(10 * time.Minute)
	s.sandboxes = e2efixture.NewSandboxes(ctx, t, s.cluster.Conn, &apiv1.ResourceReference{Namespace: namespace, Name: "upgrade-sandbox"}, installedKagentImage(t, kube), workerPool)
	var sandboxIDs []string
	for range 2 {
		id := s.sandboxes.Create(ctx, t, sandboxLifetime).GetId()
		s.sandboxes.Write(ctx, t, id, sandboxFile, []byte(id))
		sandboxIDs = append(sandboxIDs, id)
	}
	_, err := s.sandboxes.Client.SuspendSandbox(ctx, &apiv1.SuspendSandboxRequest{SandboxId: sandboxIDs[1]})
	require.NoError(t, err)
	s.sandboxes.Wait(ctx, t, sandboxIDs[1], apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED)
	if product.Seed != nil {
		product.Seed(t, s.cluster)
	}

	s.step(5, "suspend every Actor, then record the schema and the migration versions")
	// The upgrade replaces the worker pods when the Substrate version
	// changes, and a running Actor crashes without a snapshot, because
	// Substrate does not suspend it first. Every Actor is at rest until
	// Substrate handles running Actors across a worker replacement. A custom
	// worker controller is part of the 1.2 upgrade plan discussed in
	// https://github.com/agent-substrate/substrate/issues/4480.
	_, err = s.sandboxes.Client.SuspendSandbox(ctx, &apiv1.SuspendSandboxRequest{SandboxId: sandboxIDs[0]})
	require.NoError(t, err)
	s.sandboxes.Wait(ctx, t, sandboxIDs[0], apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED)
	for _, c := range conversations {
		s.waitForActor(c, ateapipb.ActorState_ACTOR_STATE_SUSPENDED)
	}
	previousSchema := db.schema(t, kagentsetup.Schema)
	previousVersions := migrate.status(t, kagentsetup.Schema)
	t.Logf("previous migration versions: %+v", previousVersions)

	s.step(6, "upgrade while a probe sends requests")
	restarts := watchControllerRestarts(t, kube, s.labels)
	var upgradeRetries probeRetries
	sent, failures := probeWhile(t, s.labels, sessionProbe(target, completed.session.ID, product.DialOptions, &upgradeRetries), func() { product.Upgrade(t) })
	upgradeRestarts := restarts()

	s.step(7, "check the probe, the controller restarts, and the worker image")
	t.Logf("probe sent %d requests during the upgrade, and redialed %d connections for %s of at most %s", sent, len(upgradeRetries.log), upgradeRetries.redial, maxProbeRedial)
	for _, retry := range upgradeRetries.log {
		t.Logf("probe redialed a connection: %s", retry)
	}
	require.Positive(t, sent, "the probe sent no requests")
	require.Empty(t, failures, "requests failed during the upgrade:\n%s", strings.Join(failures, "\n"))
	require.LessOrEqual(t, upgradeRetries.redial, maxProbeRedial,
		"the probe redialed connections for %s, more than %s. New connections fail while a controller pod terminates (https://github.com/kagent-dev/kagent/issues/3928)", upgradeRetries.redial, maxProbeRedial)
	requireNoRestarts(t, upgradeRestarts)
	waitForWorkers(t, kube, workerPool, product.WorkerImage)

	s.step(8, "compare the schema with a clean install of the release under test")
	for _, source := range migrate.status(t, kagentsetup.Schema) {
		require.Zero(t, source.Pending, "track %s has pending migrations after the upgrade", source.Name)
	}
	db.psql(t, fmt.Sprintf("DROP SCHEMA IF EXISTS %[1]s CASCADE; CREATE SCHEMA %[1]s AUTHORIZATION %[2]s;", cleanSchema, kagentsetup.OwnerRole))
	migrate.run(t, cleanSchema, "up")
	upgradedSchema := db.schema(t, kagentsetup.Schema)
	require.Equal(t, db.schema(t, cleanSchema), upgradedSchema, "the upgraded schema differs from a clean install")
	db.psql(t, "DROP SCHEMA "+cleanSchema+" CASCADE;")

	s.step(9, "continue the previous Sessions and Sandboxes on the release under test")
	s.continueAll(conversations, sandboxIDs, StageUpgraded)

	s.step(10, "start a Session on the release under test")
	current := s.newConversation(agents[e2efixture.RuntimeKagent], false)
	s.turn(current)
	conversations = append(conversations, current)

	s.step(11, "roll the application back while a probe sends requests, and continue all Sessions and Sandboxes")
	restarts = watchControllerRestarts(t, kube, s.labels)
	// The rollback replaces controller pods of the release under test, whose
	// preStop sleep keeps them serving until routing stops sending them new
	// connections. No request may fail or need a redial.
	var rollbackRetries probeRetries
	sent, failures = probeWhile(t, s.labels, sessionProbe(target, completed.session.ID, product.DialOptions, &rollbackRetries), func() { product.Rollback(t) })
	t.Logf("probe sent %d requests during the rollback", sent)
	require.Positive(t, sent, "the probe sent no requests")
	require.Empty(t, failures, "requests failed during the rollback:\n%s", strings.Join(failures, "\n"))
	require.Empty(t, rollbackRetries.log, "the probe redialed connections during the rollback, so a controller pod with the preStop sleep refused new connections")
	// Wait until the scenario's connection reaches a serving controller before
	// the next request.
	require.NoError(t, e2efixture.WaitForControllerAPI(t.Context(), s.cluster.Conn))
	requireNoRestarts(t, restarts())
	s.continueAll(conversations, sandboxIDs, StageApplicationRolledBack)

	s.step(12, "roll the schema back with kagent db migrate")
	migrate.rollBack(t, kagentsetup.Schema, previousVersions)

	s.step(13, "compare the schema with the recorded previous schema")
	require.Equal(t, previousVersions, migrate.status(t, kagentsetup.Schema), "migration versions after the schema rollback")
	require.Equal(t, previousSchema, db.schema(t, kagentsetup.Schema), "the rolled-back schema differs from the previous schema")

	s.step(14, "continue all Sessions and Sandboxes on the previous release")
	s.continueAll(conversations, sandboxIDs, StageSchemaRolledBack)

	// A user retries an upgrade after rolling it back. The migrations run again,
	// on data that both releases wrote.
	s.step(15, "upgrade again and continue all Sessions and Sandboxes")
	restarts = watchControllerRestarts(t, kube, s.labels)
	product.Upgrade(t)
	waitForController(t, s.labels)
	require.NoError(t, e2efixture.WaitForControllerAPI(t.Context(), s.cluster.Conn))
	requireNoRestarts(t, restarts())
	for _, source := range migrate.status(t, kagentsetup.Schema) {
		require.Zero(t, source.Pending, "track %s has pending migrations after the second upgrade", source.Name)
	}
	require.Equal(t, upgradedSchema, db.schema(t, kagentsetup.Schema), "the schema after the second upgrade differs from the first")
	s.continueAll(conversations, sandboxIDs, StageUpgraded)
}

type scenario struct {
	t         *testing.T
	product   Product
	labels    map[string]string
	cluster   *Cluster
	mcp       *mockmcp.Server
	sandboxes *e2efixture.Sandboxes
}

// conversation is a Session and the turn it is waiting in, if any.
type conversation struct {
	session  *e2efixture.Session
	approval bool
	waiting  *a2atype.Task
	// turns returns the turn of each model request of the Session's Agent.
	turns func() []int
	// prompts counts the prompts sent in the Session.
	prompts int
	// actorUID is the UID of the Session's Actor when the scenario first
	// found it.
	actorUID string
}

func (s *scenario) step(number int, name string) {
	s.t.Logf("=== step %d: %s", number, name)
}

// ctx returns a request context with the fixture caller identity that is
// canceled after timeout or at cleanup.
func (s *scenario) ctx(timeout time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(e2efixture.OutgoingContext(s.t.Context()), timeout)
	s.t.Cleanup(cancel)
	return ctx
}

func (s *scenario) newConversation(agent e2efixture.CreatedMCPAgent, approval bool) *conversation {
	s.t.Helper()
	return &conversation{session: e2efixture.NewSession(s.ctx(2*time.Minute), s.t, s.cluster.Conn, namespace, agent.Name), approval: approval, turns: agent.Turns}
}

// startWaiting sends a turn that stops at the tool approval request.
func (s *scenario) startWaiting(c *conversation) {
	s.t.Helper()
	_, _, task := c.session.Send(e2efixture.HITLContext(s.ctx(turnTimeout)), s.t, e2efixture.MCPPrompt)
	c.prompts++
	require.Equal(s.t, a2atype.TaskStateInputRequired, task.Status.State, "turn waiting for tool approval: %s", e2efixture.TaskText(task))
	c.waiting = task
}

// turn completes one turn: it approves the waiting tool call, or sends a new
// prompt and approves its tool call when the agent needs approval. It then
// checks that the model saw every prompt of the Session, that the Session kept
// its Actor, and that each tool call carried a JWT for that Actor.
func (s *scenario) turn(c *conversation) {
	s.t.Helper()
	ctx := e2efixture.HITLContext(s.ctx(turnTimeout))
	before := len(s.mcp.Requests())
	turnsBefore := len(c.turns())
	task := c.waiting
	if task == nil {
		_, _, task = c.session.Send(ctx, s.t, e2efixture.MCPPrompt)
		c.prompts++
	}
	if c.approval {
		require.Equal(s.t, a2atype.TaskStateInputRequired, task.Status.State, "turn before tool approval: %s", e2efixture.TaskText(task))
		_, task = c.session.DecideTool(ctx, s.t, task, true, "")
		c.waiting = nil
	}
	require.Equal(s.t, a2atype.TaskStateCompleted, task.Status.State, "turn: %s", e2efixture.TaskText(task))
	require.Contains(s.t, e2efixture.TaskText(task), e2efixture.MCPResult)
	// The turn of a model request counts the prompts in its history. A Session
	// that lost its history sends fewer.
	turns := c.turns()[turnsBefore:]
	require.NotEmpty(s.t, turns, "the turn sent no model request")
	require.Equal(s.t, c.prompts, slices.Max(turns), "Session %s: prompts in the model request history", c.session.ID)

	actor, err := e2efixture.FindSubstrateActor(ctx, c.session.System, namespace, substrate.ActorName(c.session.ID))
	require.NoError(s.t, err)
	require.NotNil(s.t, actor, "Session %s has no Actor", c.session.ID)
	s.keepActor(c, actor)
	calls := 0
	for _, request := range s.mcp.Requests()[before:] {
		if bytes.Contains(request.Body, []byte(`"method":"tools/call"`)) {
			calls++
			e2efixture.AssertInjectedActorJWT(s.t, strings.TrimPrefix(request.Headers.Get("Authorization"), "Bearer "), mcpAudience, actor.GetMetadata().GetUid())
		}
	}
	require.Positive(s.t, calls, "the turn did not call the MCP tool")
}

func (s *scenario) waitForActor(c *conversation, state ateapipb.ActorState) {
	s.t.Helper()
	ctx := s.ctx(2 * time.Minute)
	var last *ateapipb.Actor
	err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		actor, err := e2efixture.FindSubstrateActor(ctx, c.session.System, namespace, substrate.ActorName(c.session.ID))
		if err != nil {
			return false, err
		}
		last = actor
		return actor.GetStatus().GetState() == state, nil
	})
	require.NoError(s.t, err, "Actor of Session %s did not reach %s; last status: %v", c.session.ID, state, last.GetStatus())
	s.keepActor(c, last)
}

// keepActor records the UID of the Session's Actor the first time, and then
// checks that the Actor was not replaced.
func (s *scenario) keepActor(c *conversation, actor *ateapipb.Actor) {
	s.t.Helper()
	if c.actorUID == "" {
		c.actorUID = actor.GetMetadata().GetUid()
		return
	}
	require.Equal(s.t, c.actorUID, actor.GetMetadata().GetUid(), "Session %s has a new Actor", c.session.ID)
}

// continueAll completes a turn in each conversation, checks each Sandbox, and
// runs the product's checks.
func (s *scenario) continueAll(conversations []*conversation, sandboxIDs []string, stage Stage) {
	s.t.Helper()
	for _, c := range conversations {
		s.turn(c)
	}
	for _, id := range sandboxIDs {
		s.checkSandbox(id)
	}
	if s.product.Verify != nil {
		s.product.Verify(s.t, s.cluster, stage)
	}
}

// checkSandbox resumes the Sandbox when it is suspended, then reads its file
// and runs a command. A Sandbox keeps its files, not its processes.
func (s *scenario) checkSandbox(id string) {
	s.t.Helper()
	ctx := s.ctx(5 * time.Minute)
	var sandbox *apiv1.Sandbox
	err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		response, err := s.sandboxes.Client.GetSandbox(ctx, &apiv1.GetSandboxRequest{SandboxId: id})
		sandbox = response.GetSandbox()
		return err == nil && sandbox.GetOperation() == apiv1.RuntimeOperation_RUNTIME_OPERATION_NONE, err
	})
	require.NoError(s.t, err, "Sandbox %s did not settle; last: %v", id, sandbox)
	if sandbox.GetState() == apiv1.RuntimeState_RUNTIME_STATE_SUSPENDED {
		_, err := s.sandboxes.Client.ResumeSandbox(ctx, &apiv1.ResumeSandboxRequest{SandboxId: id})
		require.NoError(s.t, err)
		s.sandboxes.Wait(ctx, s.t, id, apiv1.RuntimeState_RUNTIME_STATE_READY)
	}
	require.Equal(s.t, id, string(s.sandboxes.Read(ctx, s.t, id, sandboxFile)), "Sandbox %s lost its file", id)
	stdout, stderr := s.sandboxes.Run(ctx, s.t, id, "sh", "-c", "echo ok")
	require.Equal(s.t, "ok\n", stdout, "Sandbox %s command; stderr: %s", id, stderr)
}

// requireNoRestarts fails for each controller pod that restarted.
func requireNoRestarts(t *testing.T, restarts map[string]int32) {
	t.Helper()
	for pod, count := range restarts {
		require.Zero(t, count, "controller pod %s restarted", pod)
	}
}

// probeWhile runs change while request is sent every probeInterval, and keeps
// probing until the replaced controller pods are gone and routing has settled.
// It returns the number of requests and each failure.
func probeWhile(t *testing.T, labels map[string]string, request func(context.Context) error, change func()) (int, []string) {
	t.Helper()
	probe := startProbe(t.Context(), probeInterval, probeTimeout, request)
	change()
	waitForController(t, labels)
	// kube-proxy stops routing to a deleted pod after a delay; clients that
	// connect in that window must also succeed.
	time.Sleep(probeSettle)
	return probe.finish()
}

// probeRetries records the connections a probe redialed, and the total time it
// spent redialing them.
type probeRetries struct {
	log    []string
	redial time.Duration
}

// sessionProbe alternates a read and a write of one Session. Each request
// opens a new connection to target without waiting for readiness, so it
// reaches the Service as a new client does. A connection that cannot be opened
// is redialed as connect describes, because for a few seconds after a
// controller pod starts terminating, new connections to it are refused or time
// out (https://github.com/kagent-dev/kagent/issues/3928). Any other error
// fails the request.
func sessionProbe(target, sessionID string, dialOptions []grpc.DialOption, retries *probeRetries) func(context.Context) error {
	requests := 0
	return func(ctx context.Context) error {
		requests++
		tcp, err := connect(ctx, target, retries)
		if err != nil {
			return err
		}
		used := false
		conn, err := grpc.NewClient("passthrough:///"+target, append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				// The request uses the connection opened above, and never a new one.
				if used {
					return nil, errors.New("probe connection closed")
				}
				used = true
				return tcp, nil
			})}, dialOptions...)...)
		if err != nil {
			_ = tcp.Close()
			return err
		}
		defer conn.Close()
		sessions := apiv1.NewSessionServiceClient(conn)
		ctx = e2efixture.OutgoingContext(ctx)
		if requests%2 == 0 {
			_, err = sessions.UpdateSessionName(ctx, &apiv1.UpdateSessionNameRequest{SessionId: sessionID, Name: fmt.Sprintf("probe %d", requests)})
			return err
		}
		_, err = sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: sessionID})
		return err
	}
}

// connect opens a TCP connection to target. When the first attempt fails
// before ctx ends, it redials every second until ctx ends, and adds the
// connection and the time from the first attempt to the end to retries.
func connect(ctx context.Context, target string, retries *probeRetries) (net.Conn, error) {
	started := time.Now()
	tcp, err := dialTCP(ctx, target)
	if err == nil {
		return tcp, nil
	}
	if ctx.Err() != nil {
		// The probe stopped during the dial, so the controller refused nothing.
		return nil, err
	}
	retries.log = append(retries.log, fmt.Sprintf("%s: %v", started.UTC().Format(time.RFC3339Nano), err))
	defer func() { retries.redial += time.Since(started) }()
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("connect until the request timed out: %w", err)
		case <-time.After(time.Second):
		}
		if tcp, err = dialTCP(ctx, target); err == nil {
			return tcp, nil
		}
	}
}

// dialTCP opens a TCP connection to target within two seconds.
func dialTCP(ctx context.Context, target string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", target)
}

// installedKagentImage returns the kagent runtime image of the installed
// release, which is digest-pinned as a SandboxTemplate requires.
func installedKagentImage(t *testing.T, kube ctrlclient.Client) string {
	t.Helper()
	configMap := &corev1.ConfigMap{}
	require.NoError(t, kube.Get(t.Context(), ctrlclient.ObjectKey{Namespace: namespace, Name: controllerName}, configMap))
	var config struct {
		HarnessImages *configv1.HarnessImagesConfig `json:"harnessImages"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(configMap.Data["controller.yaml"]), &config))
	require.NotEmpty(t, config.HarnessImages.GetKagent(), "installed controller configuration has no kagent runtime image")
	return config.HarnessImages.GetKagent()
}
