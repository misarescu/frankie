package store

import (
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// M21 (D277): the step metrics list a project's agent steps in a window with
// their node and times, and no other project's.
func TestListAgentStepMetrics_M21(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	is := mustIssue(t, s, p.ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	ctx := t.Context()
	agent, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "lint", Attempt: 1, Kind: domain.StepGate}); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	ready := created.Add(40 * time.Second)
	if _, err := s.SetStepRunStartup(ctx, agent.ID, StepStartupRecord{Role: "coder", Node: "agent-1", PodCreatedAt: &created, PodReadyAt: &ready}); err != nil {
		t.Fatal(err)
	}
	// A repeat without a node keeps it.
	if _, err := s.SetStepRunStartup(ctx, agent.ID, StepStartupRecord{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetStepRunResources(ctx, agent.ID, domain.StepResources{PeakMemoryBytes: 1 << 30, CPUSeconds: 12}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAgentStepMetrics(ctx, p.ID, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil || len(got) != 1 {
		t.Fatalf("metrics = %+v, %v; want the one agent step", got, err)
	}
	m := got[0]
	if m.StepRunID != agent.ID || m.IssueKey != is.Key || m.Role != "coder" || m.Node != "agent-1" ||
		m.PodReadyAt == nil || !m.PodReadyAt.Equal(ready) || m.PeakMemoryBytes == nil || *m.PeakMemoryBytes != 1<<30 || m.CPUSeconds == nil {
		t.Errorf("metric = %+v", m)
	}
	if got, err = s.ListAgentStepMetrics(ctx, p.ID, time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)); err != nil || len(got) != 0 {
		t.Errorf("a later window lists %+v, %v", got, err)
	}
	if got, err = s.ListAgentStepMetrics(ctx, domain.NewID(), time.Now().Add(-time.Hour), time.Now().Add(time.Hour)); err != nil || len(got) != 0 {
		t.Errorf("another project lists %+v, %v", got, err)
	}
}
