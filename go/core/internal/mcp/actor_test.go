package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	authimpl "github.com/kagent-dev/kagent/go/core/internal/httpserver/auth"
	"github.com/kagent-dev/kagent/go/core/internal/jwttest"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
	"github.com/kagent-dev/kagent/go/core/internal/service/accessrequest"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestReportBlockerTool(t *testing.T) {
	t.Run("Given an actor with forged user headers, when it reports a denied origin, assert that identity comes from its session and the report opens a pending request", func(t *testing.T) {
		f := newActorFixture(t)
		output := f.callAsActor(t, map[string]any{"target": "https://api.github.com/repos/x", "action": "curl -s https://api.github.com/repos/x", "error": "Could not resolve host", "reason": "List PRs for alice"})
		require.Equal(t, []database.BlockerReport{{
			SessionID: f.session.Id, Creator: "owner",
			AgentUID: "agent-uid", AgentNamespace: "team-a", AgentName: "agent",
			Target: "https://api.github.com/repos/x", Action: "curl -s https://api.github.com/repos/x", Error: "Could not resolve host", Reason: "List PRs for alice",
			Kind: "egress", Key: "https://api.github.com:443",
		}}, f.store.reports)
		require.Equal(t, database.ReportLimits{Open: 20, Total: 200}, f.store.limits)
		require.Equal(t, reportBlockerOutput{
			ID: "request-1", Kind: "egress", Key: "https://api.github.com:443", Status: "pending",
			Message: "https://api.github.com:443 is not granted to this agent. Tell the user what you need and end your turn. The user will tell you when to try again.",
		}, output)
	})
	t.Run("Given an actor, when it reports a target that names no host, assert that it hears kagent cannot grant it and no request opens", func(t *testing.T) {
		f := newActorFixture(t)
		output := f.callAsActor(t, map[string]any{"target": "pods/team-a", "action": "kubectl get pods -n team-a", "error": "forbidden: cannot list pods", "reason": "r"})
		require.Len(t, f.store.reports, 1)
		require.Empty(t, f.store.reports[0].Kind)
		require.Equal(t, reportBlockerOutput{
			Status: "not_grantable", Message: "kagent can only grant network access, so the user has to fix this another way. Tell the user what you need and end your turn.",
		}, output)
	})
	t.Run("Given an actor whose agent grants the origin, when it reports the origin, assert that it hears no block was found and no request opens", func(t *testing.T) {
		f := newActorFixture(t)
		f.store.grants = map[string][]string{"rev-1": {"https://api.github.com"}}
		output := f.callAsActor(t, map[string]any{"target": "https://api.github.com/x", "action": "curl https://api.github.com/x", "error": "500", "reason": "r"})
		require.Empty(t, f.store.reports[0].Kind)
		require.Equal(t, reportBlockerOutput{
			Kind: "egress", Key: "https://api.github.com:443", Status: "no_block_found",
			Message: "Policy allows https://api.github.com:443. If you called a different scheme, host, or port, report the exact URL you called. Otherwise the failure is not access; treat it as an outage.",
		}, output)
	})
	t.Run("Given an actor upgrading to a revision that grants the origin, when it reports the origin, assert that triage reads the target revision and finds no block", func(t *testing.T) {
		f := newActorFixture(t)
		f.store.targetRevision = "rev-2"
		f.store.grants = map[string][]string{"rev-2": {"https://api.github.com"}}
		output := f.callAsActor(t, map[string]any{"target": "https://api.github.com/x", "action": "curl https://api.github.com/x", "error": "500", "reason": "r"})
		require.Empty(t, f.store.reports[0].Kind)
		require.Equal(t, "no_block_found", output.Status)
	})
	t.Run("Given an actor, when it reports a metadata address, assert that it hears no grant can allow it and no request opens", func(t *testing.T) {
		f := newActorFixture(t)
		output := f.callAsActor(t, map[string]any{"target": "http://169.254.169.254/latest", "error": "connection refused", "reason": "r"})
		require.Empty(t, f.store.reports[0].Kind)
		require.Zero(t, f.store.policyReads)
		require.Equal(t, reportBlockerOutput{
			Kind: "egress", Status: "not_grantable",
			Message: "No grant can allow this target. Tell the user what you need and end your turn.",
		}, output)
	})
	t.Run("Given an actor, when it reports without an action, assert that the report is stored with an empty action", func(t *testing.T) {
		f := newActorFixture(t)
		f.callAsActor(t, map[string]any{"target": "https://api.github.com", "error": "e", "reason": "r"})
		require.Len(t, f.store.reports, 1)
		require.Empty(t, f.store.reports[0].Action)
	})
	t.Run("Given an actor, when it reports oversized text with NUL bytes, assert that each field is cleaned and truncated", func(t *testing.T) {
		f := newActorFixture(t)
		f.callAsActor(t, map[string]any{
			"target": "https://example.com/\x00" + strings.Repeat("t", 3000), "action": "curl \x00" + strings.Repeat("a", 3000),
			"error": "x" + strings.Repeat("é", 3000), "reason": strings.Repeat("r", 2000),
		})
		got := f.store.reports[0]
		require.Len(t, got.Target, 2048)
		require.NotContains(t, got.Target, "\x00")
		require.Equal(t, "curl "+strings.Repeat("a", 2048-5), got.Action)
		require.Len(t, got.Error, 4096-1, "a split rune is dropped")
		require.True(t, utf8.ValidString(got.Error))
		require.Len(t, got.Reason, 1024)
	})
	for _, target := range []string{" \x00 ", "\x00 \x00"} {
		t.Run(fmt.Sprintf("Given an actor, when it reports the blank target %q, assert that the tool returns an error and stores nothing", target), func(t *testing.T) {
			f := newActorFixture(t)
			result := f.call(t, f.actorHeaders, map[string]any{"target": target, "action": "curl", "error": "e", "reason": "r"})
			require.True(t, result.IsError)
			require.Empty(t, f.store.reports)
			require.Zero(t, f.store.policyReads)
		})
	}
	limits := []struct {
		name    string
		err     error
		message string
	}{
		{"open request", database.ErrOpenRequestLimit, "This session has made 20 new access requests, the maximum. Do not report more."},
		{"total report", database.ErrReportLimit, "This session has reported 200 blockers, the maximum. Do not report more."},
	}
	for _, s := range limits {
		t.Run("Given a session at its "+s.name+" limit, when the actor reports, assert that the tool error names the limit", func(t *testing.T) {
			f := newActorFixture(t)
			f.store.err = fmt.Errorf("wrapped: %w", s.err)
			result := f.call(t, f.actorHeaders, map[string]any{"target": "https://api.github.com", "action": "curl https://api.github.com", "error": "e", "reason": "r"})
			require.True(t, result.IsError)
			require.Equal(t, s.message, result.Content[0].(*mcp.TextContent).Text)
		})
	}
	t.Run("Given a user caller, when it calls the tool, assert that it is refused before triage", func(t *testing.T) {
		f := newActorFixture(t)
		result := f.call(t, http.Header{"X-User-Id": {"owner"}}, map[string]any{"target": "https://api.github.com", "action": "curl https://api.github.com", "error": "e", "reason": "r"})
		require.True(t, result.IsError)
		require.Empty(t, f.store.reports)
		require.Zero(t, f.store.policyReads)
	})
}

func TestReportBlockerSchema(t *testing.T) {
	t.Run("Given the actor MCP server, when an actor lists its tools, assert that report_blocker requires target, error, and reason, and action is optional", func(t *testing.T) {
		f := newActorFixture(t)
		tools, err := f.connect(t, f.actorHeaders).ListTools(t.Context(), nil)
		require.NoError(t, err)
		require.Len(t, tools.Tools, 1)
		raw, err := json.Marshal(tools.Tools[0].InputSchema)
		require.NoError(t, err)
		var schema struct {
			Required   []string
			Properties map[string]struct{ Type, Description string }
		}
		require.NoError(t, json.Unmarshal(raw, &schema))
		require.Equal(t, []string{"target", "error", "reason"}, schema.Required)
		require.Equal(t, map[string]struct{ Type, Description string }{
			"target": {"string", "The one thing your task needs that failed, by name: a URL, host, Kubernetes resource, credential, MCP tool, or model. Not a command."},
			"action": {"string", "The exact command you ran or tool you called."},
			"error":  {"string", "The error text you saw, copied as is."},
			"reason": {"string", "Why your task needs it, in one sentence."},
		}, schema.Properties)
	})
}

type actorFixture struct {
	store        *blockerReportStore
	session      *apiv1.Session
	url          string
	actorHeaders http.Header
}

func newActorFixture(t *testing.T) *actorFixture {
	t.Helper()
	id := uuid.NewString()
	session := &apiv1.Session{
		Id: id, Creator: "owner", PreparedRevision: "rev-1",
		A2AAuthority: substrate.ActorHost("team-a", substrate.ActorName(id), ""),
		Agent:        &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "agent"}, Uid: "agent-uid"},
	}
	store := &blockerReportStore{session: session}
	issuer := jwttest.New(t)
	verifier, err := substrate.NewActorJWTVerifier(t.Context(), issuer.URL, issuer.CAFile, substrate.RuntimeJWTAudience)
	require.NoError(t, err)
	provider := runtimeauth.NewProvider(&authimpl.InsecureAuthenticator{}, verifier, store, issuer.URL)
	server := httptest.NewServer(auth.AuthnMiddleware(provider)(NewActorHandler(accessrequest.NewService(store, nil, nil))))
	t.Cleanup(server.Close)
	token := "Bearer " + issuer.Token(t, issuer.Claims("team-a", substrate.ActorName(id), "actor-uid"))
	return &actorFixture{store: store, session: session, url: server.URL,
		actorHeaders: http.Header{"Authorization": {token}, "X-User-Id": {"forged"}, "X-Agent-Name": {"forged"}}}
}

func (f *actorFixture) callAsActor(t *testing.T, args map[string]any) reportBlockerOutput {
	t.Helper()
	return structured[reportBlockerOutput](t, f.call(t, f.actorHeaders, args))
}

func (f *actorFixture) call(t *testing.T, headers http.Header, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := f.connect(t, headers).CallTool(t.Context(), &mcp.CallToolParams{Name: "report_blocker", Arguments: args})
	require.NoError(t, err)
	return result
}

func (f *actorFixture) connect(t *testing.T, headers http.Header) *mcp.ClientSession {
	t.Helper()
	httpClient := &http.Client{Transport: actorHeaderTransport{headers: headers}}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: f.url, HTTPClient: httpClient}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

type actorHeaderTransport struct{ headers http.Header }

func (h actorHeaderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	maps.Copy(r.Header, h.headers)
	return http.DefaultTransport.RoundTrip(r)
}

type blockerReportStore struct {
	accessrequest.Store // only the report path is used
	session             *apiv1.Session
	targetRevision      string              // set while the session upgrades
	grants              map[string][]string // by revision
	policyReads         int
	err                 error
	reports             []database.BlockerReport
	limits              database.ReportLimits
}

func (s *blockerReportStore) GetSessionForRuntime(_ context.Context, id, uid string) (*apiv1.Session, error) {
	if id != s.session.Id || uid != "actor-uid" {
		return nil, database.ErrNotFound
	}
	return s.session, nil
}

// GetSessionEgressTarget reads the upgrade target revision while one is set, as the store does.
func (s *blockerReportStore) GetSessionEgressTarget(_ context.Context, id string) (database.RuntimeEgressTarget, error) {
	if id != s.session.Id {
		return database.RuntimeEgressTarget{}, database.ErrNotFound
	}
	return database.RuntimeEgressTarget{ID: id, Revision: cmp.Or(s.targetRevision, s.session.PreparedRevision)}, nil
}

// GetRuntimeEgressPolicy fails for any session but the caller's, or a revision it does not pin.
func (s *blockerReportStore) GetRuntimeEgressPolicy(_ context.Context, id, revision string) (egress.Access, []egress.SessionGrantStatus, error) {
	s.policyReads++
	if id != s.session.Id || (revision != s.session.PreparedRevision && revision != s.targetRevision) {
		return egress.Access{}, nil, errors.New("unexpected session")
	}
	access, err := egress.CanonicalAccess(s.grants[revision], nil, nil)
	return access, nil, err
}

func (s *blockerReportStore) AddBlockerReport(_ context.Context, report database.BlockerReport, limits database.ReportLimits) (*database.AccessRequest, error) {
	s.limits = limits
	s.reports = append(s.reports, report)
	if s.err != nil || report.Kind == "" {
		return nil, s.err
	}
	return &database.AccessRequest{ID: "request-1", Kind: report.Kind, Key: report.Key}, nil
}
