// Package accessrequest records what agents ask for with report_blocker, groups
// blocked reports into access requests, and allows a key at one of two levels: a
// session grant, which kagent stores and applies to one session, or an agent policy,
// an EgressPolicy the user adds to the Agent for every session.
package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

const (
	maxTarget            = 2048
	maxAction            = 2048
	maxError             = 4096
	maxReason            = 1024
	maxOpenPerSession    = 20
	maxReportsPerSession = 200
)

type Store interface {
	runtimeauth.SessionStore
	sessionGrantStore
	AddBlockerReport(ctx context.Context, report database.BlockerReport, limits database.ReportLimits) (*database.AccessRequest, error)
	GetAccessRequest(ctx context.Context, id, viewer string) (*database.AccessRequest, []database.StoredBlockerReport, error)
	HasBlockerReport(ctx context.Context, id, sessionID, creator string) (bool, error)
	// GetSession fails with ErrNotFound unless userID created the live session.
	GetSession(ctx context.Context, id, userID string) (*apiv1.Session, error)
}

var _ Store = (*database.Client)(nil)

// Input is one report_blocker call; Action is optional.
type Input struct{ Target, Action, Error, Reason string }

// KindEgress is the only access request kind: an origin the agent could not reach.
// Every Finding is of this kind.
const KindEgress = "egress"

// Verdict is triage's answer for a report.
type Verdict string

const (
	// Blocked means controller state denies the target and a grant could allow it.
	Blocked Verdict = "blocked"
	// NoBlockFound means controller state allows the target: the failure is not access, or the agent
	// reported a different target than it called.
	NoBlockFound Verdict = "no_block_found"
	// NotGrantable means the target is a host but no grant can allow it.
	NotGrantable Verdict = "not_grantable"
)

// Finding is triage's claim on a report. Key names the target within the kind;
// a Blocked finding's Key dedupes its access request.
type Finding struct {
	Verdict Verdict
	Key     string
}

// Result is what a report led to. Finding is nil when triage did not claim it;
// Request is set when the finding is Blocked.
type Result struct {
	Finding *Finding
	Request *database.AccessRequest
}

type Service struct {
	store         Store
	agents        *kubecrud.Service[*v1alpha3.Agent, *v1alpha3.AgentList]
	sessionEgress sessionEgress
}

// NewService authorizes session grants through agents, which checks the caller's own
// permissions, and applies them to actors.
func NewService(store Store, agents *kubecrud.Service[*v1alpha3.Agent, *v1alpha3.AgentList], actors substrate.EgressClient) *Service {
	return &Service{store: store, agents: agents, sessionEgress: sessionEgress{store: store, actors: actors}}
}

// Report records a report_blocker call from the calling actor's session. A blocked
// report joins the Agent's access request for its key, or opens one.
func (s *Service) Report(ctx context.Context, in Input) (Result, error) {
	session, err := runtimeauth.Session(ctx, s.store)
	if err != nil {
		return Result{}, err
	}
	ref := session.GetAgent().GetRef()
	report := database.BlockerReport{
		SessionID: session.Id, Creator: session.Creator,
		AgentUID: session.GetAgent().GetUid(), AgentNamespace: ref.GetNamespace(), AgentName: ref.GetName(),
		Target: strings.TrimSpace(truncate(in.Target, maxTarget)), Action: strings.TrimSpace(truncate(in.Action, maxAction)),
		Error: truncate(in.Error, maxError), Reason: truncate(in.Reason, maxReason),
	}
	if report.Target == "" {
		return Result{}, serviceerrors.NewInvalidArgument("target is required", nil)
	}
	finding, err := s.sessionEgress.Triage(ctx, report.Target, session.Id)
	if err != nil {
		return Result{}, serviceerrors.NewInternal("Failed to triage the report", err)
	}
	if finding != nil && finding.Verdict == Blocked {
		report.Kind, report.Key = KindEgress, finding.Key
	}
	request, err := s.store.AddBlockerReport(ctx, report, database.ReportLimits{Open: maxOpenPerSession, Total: maxReportsPerSession})
	switch {
	case errors.Is(err, database.ErrOpenRequestLimit):
		return Result{}, serviceerrors.NewResourceExhausted(fmt.Sprintf("This session has made %d new access requests, the maximum. Do not report more.", maxOpenPerSession), err)
	case errors.Is(err, database.ErrReportLimit):
		return Result{}, serviceerrors.NewResourceExhausted(fmt.Sprintf("This session has reported %d blockers, the maximum. Do not report more.", maxReportsPerSession), err)
	case errors.Is(err, database.ErrNotFound):
		return Result{}, serviceerrors.NewNotFound("The session was not found", err)
	case err != nil:
		return Result{}, serviceerrors.NewInternal("Failed to record the report", err)
	}
	return Result{Finding: finding, Request: request}, nil
}

// truncate keeps at most n bytes of valid UTF-8 without NUL, which PostgreSQL text rejects.
func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
