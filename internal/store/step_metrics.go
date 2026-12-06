package store

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/store/db"
)

// AgentStepMetric is one agent step's startup times, node and usage, for the
// density measurements (M21, D277).
type AgentStepMetric struct {
	StepRunID       uuid.UUID  `json:"stepRunId"`
	IssueKey        string     `json:"issueKey"`
	Role            string     `json:"role"`
	Node            string     `json:"node"`
	CreatedAt       time.Time  `json:"createdAt"`
	PodCreatedAt    *time.Time `json:"podCreatedAt"`
	PodScheduledAt  *time.Time `json:"podScheduledAt"`
	PodReadyAt      *time.Time `json:"podReadyAt"`
	FirstOutputAt   *time.Time `json:"firstOutputAt"`
	FinishedAt      *time.Time `json:"finishedAt"`
	PeakMemoryBytes *int64     `json:"peakMemoryBytes"`
	CPUSeconds      *float64   `json:"cpuSeconds"`
}

// ListAgentStepMetrics lists a project's agent steps created in [since, until).
func (s *Store) ListAgentStepMetrics(ctx context.Context, projectID uuid.UUID, since, until time.Time) ([]AgentStepMetric, error) {
	rows, err := s.q.ListAgentStepMetrics(ctx, db.ListAgentStepMetricsParams{ProjectID: projectID, Since: since, Until: until})
	if err != nil {
		return nil, mapErr("list agent step metrics", err)
	}
	out := make([]AgentStepMetric, 0, len(rows))
	for _, r := range rows {
		out = append(out, AgentStepMetric{StepRunID: r.ID, IssueKey: r.IssueKey, Role: deref(r.Role), Node: deref(r.NodeName),
			CreatedAt: r.CreatedAt, PodCreatedAt: r.PodCreatedAt, PodScheduledAt: r.PodScheduledAt, PodReadyAt: r.PodReadyAt,
			FirstOutputAt: r.FirstOutputAt, FinishedAt: r.FinishedAt, PeakMemoryBytes: r.PeakMemoryBytes, CPUSeconds: r.CpuSeconds})
	}
	return out, nil
}
