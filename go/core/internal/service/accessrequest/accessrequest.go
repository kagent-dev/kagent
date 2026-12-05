// Package accessrequest records what agents ask for with report_blocker, keeps a session's
// blocked reports as its access requests, and allows a key at one of two levels: a
// session grant, which kagent stores and applies to one session, or an agent policy,
// an EgressPolicy the user adds to the Agent for every session.
package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const (
	maxTarget             = 2048
	maxReason             = 1024
	maxRequestsPerSession = 100
)

type Store interface {
	runtimeauth.SessionStore
	sessionGrantStore
	AddBlockerReport(ctx context.Context, report database.BlockerReport, limit int) (*database.AccessRequest, error)
	// GetAccessRequest fails with ErrNotFound unless creator created the request's live session.
	GetAccessRequest(ctx context.Context, id, creator string) (*database.StoredAccessRequest, error)
	// GetSession fails with ErrNotFound unless userID created the live session.
	GetSession(ctx context.Context, id, userID string) (*apiv1.Session, error)
}

var _ Store = (*database.Client)(nil)

// Input is what kagent keeps of a report_blocker call.
type Input struct{ Target, Reason string }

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
	authorizer    auth.Authorizer
	sessionEgress sessionEgress
}

// NewService checks session grants with authorizer and applies them to actors.
func NewService(store Store, authorizer auth.Authorizer, actors substrate.EgressClient) *Service {
	return &Service{store: store, authorizer: authorizer, sessionEgress: sessionEgress{store: store, actors: actors}}
}

// Report triages a report_blocker call from the calling actor's session. Only a blocked
// report is stored: it opens the session's access request for its key, or joins it.
func (s *Service) Report(ctx context.Context, in Input) (Result, error) {
	session, err := runtimeauth.Session(ctx, s.store)
	if err != nil {
		return Result{}, err
	}
	target := strings.TrimSpace(truncate(in.Target, maxTarget))
	if target == "" {
		return Result{}, serviceerrors.NewInvalidArgument("target is required", nil)
	}
	finding, err := s.sessionEgress.Triage(ctx, target, session.Id)
	if err != nil {
		return Result{}, serviceerrors.NewInternal("Failed to triage the report", err)
	}
	if finding == nil || finding.Verdict != Blocked {
		return Result{Finding: finding}, nil
	}
	report := database.BlockerReport{SessionID: session.Id, Kind: KindEgress, Key: finding.Key, Target: target, Reason: truncate(in.Reason, maxReason)}
	request, err := s.store.AddBlockerReport(ctx, report, maxRequestsPerSession)
	switch {
	case errors.Is(err, database.ErrAccessRequestLimit):
		return Result{}, serviceerrors.NewResourceExhausted(fmt.Sprintf("This session has made %d access requests, the maximum. Do not report more.", maxRequestsPerSession), err)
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
