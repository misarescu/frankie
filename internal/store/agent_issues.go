package store

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// AgentOrigin is the open-issue request an issue was written for (D177): the
// step run of the agent's session and the runner's request id, which together
// are the request's idempotency key.
type AgentOrigin struct {
	StepRunID uuid.UUID
	RunID     uuid.UUID
	RequestID string
}

// AgentIssueOrigin is where an agent-proposed issue came from, for the issue
// page to link back to.
type AgentIssueOrigin struct {
	RunID     uuid.UUID
	StepRunID uuid.UUID
	StepID    string
	// SourceIssueKey is the issue the run works on; empty for a run of none.
	SourceIssueKey string
}

// AgentIssue returns the issue an open-issue request wrote, when it wrote one:
// a retried session activity that sees the request again does not write twice.
func (s *Store) AgentIssue(ctx context.Context, stepRunID uuid.UUID, requestID string) (domain.Issue, bool, error) {
	row, err := s.q.GetAgentIssue(ctx, db.GetAgentIssueParams{StepRunID: stepRunID, RequestID: requestID})
	if err = mapErr("get agent issue", err); errors.Is(err, ErrNotFound) {
		return domain.Issue{}, false, nil
	} else if err != nil {
		return domain.Issue{}, false, err
	}
	return issueFromRow(row), true, nil
}

// CountAgentIssues is how many issues the step run's agent has opened.
func (s *Store) CountAgentIssues(ctx context.Context, stepRunID uuid.UUID) (int, error) {
	n, err := s.q.CountAgentIssues(ctx, stepRunID)
	if err != nil {
		return 0, mapErr("count agent issues", err)
	}
	return int(n), nil
}

// GetAgentIssueOrigin returns where an issue came from when an agent proposed
// it; ok is false for any other issue.
func (s *Store) GetAgentIssueOrigin(ctx context.Context, issueID uuid.UUID) (AgentIssueOrigin, bool, error) {
	row, err := s.q.GetAgentIssueOrigin(ctx, issueID)
	if err = mapErr("get agent issue origin", err); errors.Is(err, ErrNotFound) {
		return AgentIssueOrigin{}, false, nil
	} else if err != nil {
		return AgentIssueOrigin{}, false, err
	}
	o := AgentIssueOrigin{RunID: row.RunID, StepRunID: row.StepRunID, StepID: row.StepID}
	if row.SourceIssueKey != nil {
		o.SourceIssueKey = *row.SourceIssueKey
	}
	return o, true, nil
}

// addAgentIssue records the request a written issue answers, inside the
// transaction that records the issue.
func addAgentIssue(ctx context.Context, q *db.Queries, o AgentOrigin, issueID uuid.UUID) error {
	return mapErr("add agent issue", q.AddAgentIssue(ctx, db.AddAgentIssueParams{StepRunID: o.StepRunID, RequestID: o.RequestID, RunID: o.RunID, IssueID: issueID}))
}

// OpenAgentProposal returns an open issue of the project that an agent
// proposed under the same title once folded (D268), when there is one.
func (s *Store) OpenAgentProposal(ctx context.Context, projectID uuid.UUID, title string) (domain.Issue, bool, error) {
	row, err := s.q.FindAgentProposedByTitle(ctx, db.FindAgentProposedByTitleParams{ProjectID: projectID, FoldedTitle: domain.FoldTitle(title)})
	if err = mapErr("find agent proposal", err); errors.Is(err, ErrNotFound) {
		return domain.Issue{}, false, nil
	} else if err != nil {
		return domain.Issue{}, false, err
	}
	return issueFromRow(row), true, nil
}
