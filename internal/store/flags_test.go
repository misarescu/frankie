package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// D159: a flag is recorded off, once per project and key, with the issue that
// named it.
func TestUpsertFlag(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	stage := json.RawMessage(`{"name":"rollout","driver":"flagd"}`)

	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID, Stage: stage})
	if err != nil {
		t.Fatal(err)
	}
	if f.State != domain.RolloutOff || f.Percentage != 0 || f.AtFullSince != nil || f.HeldReason != "" || f.IssueID != is.ID ||
		f.ReleaseID != nil || f.CleanupIssueID != nil || compactJSON(t, f.Stage) != string(stage) || f.Key != "new-ui" {
		t.Fatalf("UpsertFlag = %+v", f)
	}

	other := mustIssue(t, s, p.ID, domain.IssueMerged)
	again, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: other.ID})
	if err != nil || again.ID != f.ID || again.IssueID != is.ID {
		t.Fatalf("introducing the flag again = %+v, %v; want the first row unchanged", again, err)
	}
	got, err := s.GetFlag(ctx, p.ID, "new-ui")
	if err != nil || got.ID != f.ID {
		t.Fatalf("GetFlag = %+v, %v", got, err)
	}
	if _, err := s.GetFlag(ctx, p.ID, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetFlag of an unknown key = %v, want ErrNotFound", err)
	}

	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "New UI", IssueID: is.ID}); err == nil {
		t.Error("a flag whose key is not a flag key was accepted")
	}
	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "x", IssueID: uuid.Nil}); err == nil {
		t.Error("a flag without an issue was accepted")
	}

	// The same key in another project is another flag.
	p2 := mustProject(t, s)
	is2 := mustIssue(t, s, p2.ID, domain.IssueMerged)
	if f2, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p2.ID, Key: "new-ui", IssueID: is2.ID}); err != nil || f2.ID == f.ID {
		t.Fatalf("the key in another project = %+v, %v", f2, err)
	}
}

// compactJSON is raw without the whitespace Postgres' jsonb adds.
func compactJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// D159: the list is a project's own, newest first, with the issue's key.
func TestListProjectFlags(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	if rows, err := s.ListProjectFlags(ctx, p.ID); err != nil || len(rows) != 0 {
		t.Fatalf("a project without flags = %+v, %v", rows, err)
	}
	a, b := mustIssue(t, s, p.ID, domain.IssueMerged), mustIssue(t, s, p.ID, domain.IssueMerged)
	for _, in := range []NewFlag{{ProjectID: p.ID, Key: "first", IssueID: a.ID}, {ProjectID: p.ID, Key: "second", IssueID: b.ID}} {
		if _, err := s.UpsertFlag(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	p2 := mustProject(t, s)
	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p2.ID, Key: "elsewhere", IssueID: mustIssue(t, s, p2.ID, domain.IssueMerged).ID}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListProjectFlags(ctx, p.ID)
	if err != nil || len(rows) != 2 || rows[0].Key != "second" || rows[0].IssueKey != b.Key || rows[0].IssueTitle != b.Title || rows[1].Key != "first" {
		t.Fatalf("ListProjectFlags = %+v, %v", rows, err)
	}
}

// D159: the table keeps a percentage only in the percentage state, 1 to 99.
func TestFlagStateConstraint(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: mustIssue(t, s, p.ID, domain.IssueMerged).ID})
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]string{
		"percentage state without a percentage": `state = 'percentage'`,
		"a percentage of 100":                   `state = 'percentage', percentage = 100`,
		"a percentage in another state":         `state = 'internal', percentage = 25`,
		"an unknown state":                      `state = 'half'`,
	} {
		if _, err := s.pool.Exec(ctx, `UPDATE flags SET `+set+` WHERE id = $1`, f.ID); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE flags SET state = 'percentage', percentage = 25 WHERE id = $1`, f.ID); err != nil {
		t.Errorf("25 percent was refused: %v", err)
	}
}

// D159: a run belongs to exactly one subject, now one of four; a flag's run
// has only flag_id.
func TestRunSubjectCheckWithFlags(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID})
	if err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO runs (id, issue_id, flag_id, workflow_snapshot, workflow_version, temporal_workflow_id) VALUES ($1, $2, $3, '{}', '1', 'wf')`
	if _, err := s.pool.Exec(ctx, insert, domain.NewID(), nil, f.ID); err != nil {
		t.Errorf("a run of a flag alone was refused: %v", err)
	}
	if _, err := s.pool.Exec(ctx, insert, domain.NewID(), is.ID, f.ID); err == nil {
		t.Error("a run of an issue and a flag was accepted")
	}
	if _, err := s.pool.Exec(ctx, insert, domain.NewID(), nil, nil); err == nil {
		t.Error("a run without a subject was accepted")
	}
	// The previous binary inserts runs without flag_id.
	if _, err := s.pool.Exec(ctx, `INSERT INTO runs (id, issue_id, workflow_snapshot, workflow_version, temporal_workflow_id) VALUES ($1, $2, '{}', '1', 'wf2')`, domain.NewID(), is.ID); err != nil {
		t.Errorf("a run of an issue alone was refused: %v", err)
	}
}

// flagFixture is a project with a merged issue and its flag.
func flagFixture(t *testing.T, s *Store) (domain.Project, domain.Flag) {
	t.Helper()
	p := mustProject(t, s)
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	f, err := s.UpsertFlag(t.Context(), NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID})
	if err != nil {
		t.Fatal(err)
	}
	return p, f
}

// D161: a rollout step moves the flag; reaching full starts its cleanup clock
// once and a step clears what held the rollout.
func TestSetFlagState(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, f := flagFixture(t, s)

	if _, err := s.HoldFlag(ctx, f.ID, "rejected by mihai at test-pool"); err != nil {
		t.Fatal(err)
	}
	got, err := s.SetFlagState(ctx, f.ID, domain.RolloutPercentage, 25)
	if err != nil || got.State != domain.RolloutPercentage || got.Percentage != 25 || got.HeldReason != "" || got.AtFullSince != nil {
		t.Fatalf("to 25%% = %+v, %v; want the state, no hold, no full time", got, err)
	}
	full, err := s.SetFlagState(ctx, f.ID, domain.RolloutFull, 0)
	if err != nil || full.State != domain.RolloutFull || full.Percentage != 0 || full.AtFullSince == nil {
		t.Fatalf("to full = %+v, %v", full, err)
	}
	again, err := s.SetFlagState(ctx, f.ID, domain.RolloutFull, 0)
	if err != nil || !again.AtFullSince.Equal(*full.AtFullSince) {
		t.Fatalf("to full again = %+v, %v; the cleanup clock must not restart", again, err)
	}
	back, err := s.SetFlagState(ctx, f.ID, domain.RolloutInternal, 0)
	if err != nil || back.AtFullSince != nil {
		t.Fatalf("back to internal = %+v, %v; a flag below full has no full time", back, err)
	}

	for name, c := range map[string]struct {
		state domain.RolloutState
		pct   int
	}{
		"an unknown state":                       {"half", 0},
		"percentage without a percentage":        {domain.RolloutPercentage, 0},
		"a percentage in another state":          {domain.RolloutInternal, 25},
		"a percentage of 100":                    {domain.RolloutPercentage, 100},
		"a negative percentage in another state": {domain.RolloutOff, -1},
	} {
		if _, err := s.SetFlagState(ctx, f.ID, c.state, c.pct); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := s.SetFlagState(ctx, domain.NewID(), domain.RolloutInternal, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown flag = %v, want ErrNotFound", err)
	}
}

// D161: a held flag keeps its state and says why.
func TestHoldFlag(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, f := flagFixture(t, s)
	if _, err := s.SetFlagState(ctx, f.ID, domain.RolloutTestPool, 0); err != nil {
		t.Fatal(err)
	}
	held, err := s.HoldFlag(ctx, f.ID, "no human decision within 72h0m0s")
	if err != nil || held.State != domain.RolloutTestPool || held.HeldReason != "no human decision within 72h0m0s" {
		t.Fatalf("HoldFlag = %+v, %v", held, err)
	}
	if _, err := s.HoldFlag(ctx, f.ID, " "); err == nil {
		t.Error("a hold without a reason was accepted")
	}
	got, err := s.GetFlagByID(ctx, f.ID)
	if err != nil || got.HeldReason != held.HeldReason {
		t.Errorf("GetFlagByID = %+v, %v", got, err)
	}
	if _, err := s.GetFlagByID(ctx, domain.NewID()); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetFlagByID of an unknown flag = %v, want ErrNotFound", err)
	}
}

// D161: a flag's rollout is a run of the flag; its gate shows in the project's
// list of waiting flag gates and in the approvals inbox, by flag.
func TestFlagRunsAndGates(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, f := flagFixture(t, s)

	run, err := s.CreateRun(ctx, NewRun{FlagID: f.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "flag-rollout",
		TemporalWorkflowID: "flag/" + p.KeyPrefix + "/new-ui", TemporalRunID: "t1"})
	if err != nil || run.FlagID != f.ID || run.IssueID != uuid.Nil {
		t.Fatalf("CreateRun of a flag = %+v, %v", run, err)
	}
	if _, err := s.CreateRun(ctx, NewRun{FlagID: f.ID, IssueID: f.IssueID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "x", TemporalWorkflowID: "w"}); err == nil {
		t.Error("a run of an issue and a flag was accepted")
	}
	runs, err := s.ListFlagRuns(ctx, f.ID)
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("ListFlagRuns = %+v, %v", runs, err)
	}
	if rolling, err := s.FlagsRolling(ctx, p.ID); err != nil || !rolling[f.ID] || len(rolling) != 1 {
		t.Errorf("FlagsRolling with a pending run = %v, %v", rolling, err)
	}
	for _, to := range []domain.ExecStatus{domain.ExecRunning, domain.ExecFailed} {
		if _, err := s.TransitionRun(ctx, run.ID, run.Status, to); err != nil {
			t.Fatal(err)
		}
		run.Status = to
	}
	if rolling, err := s.FlagsRolling(ctx, p.ID); err != nil || len(rolling) != 0 {
		t.Errorf("FlagsRolling with an ended run = %v, %v", rolling, err)
	}
	run, err = s.CreateRun(ctx, NewRun{FlagID: f.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "flag-rollout",
		TemporalWorkflowID: "flag/" + p.KeyPrefix + "/new-ui", TemporalRunID: "t2"})
	if err != nil {
		t.Fatal(err)
	}

	step, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "percentage-25", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenApproval(ctx, NewApproval{StepRunID: step.ID, Reason: "Roll new-ui out to 25%", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	gates, err := s.ListPendingFlagGates(ctx, p.ID)
	if err != nil || len(gates) != 1 || gates[0].FlagKey != "new-ui" || gates[0].StepRunID != step.ID || gates[0].RunID != run.ID || gates[0].Step != "percentage-25" {
		t.Fatalf("ListPendingFlagGates = %+v, %v", gates, err)
	}
	if other, err := s.ListPendingFlagGates(ctx, mustProject(t, s).ID); err != nil || len(other) != 0 {
		t.Errorf("another project's gates = %+v, %v", other, err)
	}

	pending, err := s.ListPendingApprovals(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("inbox = %+v, %v", pending, err)
	}
	if got := pending[0]; got.IssueKey != "flag-new-ui" || got.IssueTitle != "Flag new-ui of "+p.Name || got.FlagProject != p.KeyPrefix ||
		got.TemporalWorkflowID != run.TemporalWorkflowID || got.TemporalRunID != "t2" {
		t.Errorf("inbox item = %+v", got)
	}
	one, err := s.GetPendingApproval(ctx, step.ID)
	if err != nil || one.IssueKey != "flag-new-ui" || one.FlagProject != p.KeyPrefix {
		t.Errorf("GetPendingApproval = %+v, %v", one, err)
	}
}
