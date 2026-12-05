package accessrequest

import (
	"context"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

const testSessionID = "01938a5e-0000-7000-8000-000000000001"

// reportStore serves the testSessionID session and keeps the reports it is given.
type reportStore struct {
	sessionPolicy
	reports []database.BlockerReport
}

func (*reportStore) GetSessionForRuntime(context.Context, string, string) (*apiv1.Session, error) {
	return &apiv1.Session{
		Id: testSessionID, Creator: "owner", PreparedRevision: testRevision,
		A2AAuthority: substrate.ActorHost("team-a", substrate.ActorName(testSessionID), ""),
		Agent:        &apiv1.AgentProvenance{Ref: &apiv1.ResourceReference{Namespace: "team-a", Name: "agent"}, Uid: "agent-uid"},
	}, nil
}

func (s *reportStore) AddBlockerReport(_ context.Context, report database.BlockerReport, _ database.ReportLimits) (*database.AccessRequest, error) {
	s.reports = append(s.reports, report)
	return nil, nil
}
