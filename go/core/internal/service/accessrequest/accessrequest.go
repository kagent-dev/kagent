// Package accessrequest records what agents ask for with report_blocker, and groups
// blocked reports into access requests for approval.
package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/egress"
	"github.com/kagent-dev/kagent/go/core/internal/runtimeauth"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
)

const (
	maxTarget             = 2048
	maxReason             = 1024
	maxRequestsPerSession = 100
)

type Store interface {
	runtimeauth.SessionStore
	egress.PolicyStore
	AddBlockerReport(ctx context.Context, report database.BlockerReport, limit int) (*database.AccessRequest, error)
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
	store  Store
	egress egressHandler
}

func NewService(store Store) *Service {
	return &Service{store: store, egress: egressHandler{grants: store}}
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
	finding, err := s.egress.Triage(ctx, target, session.Id, session.PreparedRevision)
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
