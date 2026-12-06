package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

var triageCandidates = []domain.TriageCandidate{
	{Name: "feature", Description: "Build a change."}, {Name: "refactor", Description: "Restructure."}, {Name: "investigate", Description: "Report."},
}

// triagingIssue is a ready issue with a triage run going and the decision
// begun.
func triagingIssue(t *testing.T, s *Store) (domain.Issue, domain.Run) {
	t.Helper()
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueReady)
	r := mustRun(t, s, is.ID)
	if _, err := s.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginTriage(t.Context(), is.ID, r.ID, triageCandidates); err != nil {
		t.Fatal(err)
	}
	return is, r
}

// M21 (D270): `triage` of the project's config is stored and read back; the
// default is off.
func TestSetProjectTriageMode(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	if p.TriageMode != domain.TriageOff {
		t.Fatalf("a new project has triage %q, want off", p.TriageMode)
	}
	if err := s.SetProjectTriageMode(ctx, p.ID, domain.TriageConfirm); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProject(ctx, p.ID); got.TriageMode != domain.TriageConfirm {
		t.Errorf("triage = %q, want confirm", got.TriageMode)
	}
	if err := s.SetProjectTriageMode(ctx, p.ID, "sometimes"); err == nil {
		t.Error("an unknown mode was stored")
	}
}

// M21 (D270): auto records the pick for the issue to run; the run ends
// succeeded and a retried Activity changes nothing.
func TestRecordTriagePickAuto(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	pick := domain.TriagePick{Workflow: "refactor", Reason: "restructures"}

	for range 2 {
		d, err := s.RecordTriagePick(ctx, is.ID, r.ID, pick, false)
		if err != nil || d.State != domain.TriagePicked || d.Workflow != "refactor" || d.Picked != "refactor" || d.Reason != "restructures" {
			t.Fatalf("decision = %+v, %v", d, err)
		}
	}
	got, _ := s.GetIssue(ctx, is.ID)
	if got.Triage == nil || got.Triage.State != domain.TriagePicked || got.Status != domain.IssueReady || len(got.Triage.Candidates) != 3 {
		t.Fatalf("issue = %s, triage %+v", got.Status, got.Triage)
	}
	if run, _ := s.GetRun(ctx, r.ID); run.Status != domain.ExecSucceeded {
		t.Errorf("run = %s, want succeeded", run.Status)
	}
}

// M21 (D270): confirm records the pick and waits: the issue has no workflow
// until a person decides.
func TestRecordTriagePickConfirm(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	d, err := s.RecordTriagePick(ctx, is.ID, r.ID, domain.TriagePick{Workflow: "refactor", Reason: "restructures"}, true)
	if err != nil || d.State != domain.TriageAwaiting || d.Workflow != "" || d.Picked != "refactor" {
		t.Fatalf("decision = %+v, %v", d, err)
	}
	waiting, err := s.ListAwaitingTriage(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].ID != is.ID {
		t.Fatalf("awaiting = %+v, %v", waiting, err)
	}
}

// M21 (D270): a pick outside the candidates is refused and records nothing.
func TestRecordTriagePickRefusesAStranger(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	if _, err := s.RecordTriagePick(ctx, is.ID, r.ID, domain.TriagePick{Workflow: "perf", Reason: "x"}, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("a pick that is no candidate = %v, want ErrConflict", err)
	}
	if _, err := s.RecordTriagePick(ctx, is.ID, uuid.New(), domain.TriagePick{Workflow: "feature", Reason: "x"}, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("a pick of another run = %v, want ErrConflict", err)
	}
	if got, _ := s.GetIssue(ctx, is.ID); got.Triage.State != domain.TriageRunning {
		t.Errorf("state = %s, want running", got.Triage.State)
	}
}

// M21 (D270): a failed triage leaves the issue on the workflow it would have
// run, with the reason, and ends the run failed.
func TestFailTriage(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	for range 2 {
		d, err := s.FailTriage(ctx, is.ID, r.ID, "feature", "the session failed")
		if err != nil || d.State != domain.TriageFailed || d.Workflow != "feature" || d.Error != "the session failed" || d.Picked != "" {
			t.Fatalf("decision = %+v, %v", d, err)
		}
	}
	if run, _ := s.GetRun(ctx, r.ID); run.Status != domain.ExecFailed {
		t.Errorf("run = %s, want failed", run.Status)
	}
}

// M21 (D270): an issue is triaged once: begin again conflicts once a decision
// stands, and is harmless for the same run.
func TestBeginTriageOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	if _, err := s.BeginTriage(ctx, is.ID, r.ID, triageCandidates); err != nil {
		t.Fatalf("begin for the same run again: %v", err)
	}
	if _, err := s.RecordTriagePick(ctx, is.ID, r.ID, domain.TriagePick{Workflow: "feature", Reason: "x"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginTriage(ctx, is.ID, uuid.New(), triageCandidates); !errors.Is(err, ErrConflict) {
		t.Fatalf("begin over a decision = %v, want ErrConflict", err)
	}
}

// M21 (D270): a person confirms the pick, or overrides it with another
// candidate; only a candidate, and only while the issue waits to start.
func TestDecideTriage(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	pick := domain.TriagePick{Workflow: "refactor", Reason: "restructures"}

	is, r := triagingIssue(t, s)
	if _, err := s.DecideTriage(ctx, is.ID, "feature", "ana", now); !errors.Is(err, ErrTriageDecided) {
		t.Fatalf("deciding while triage runs = %v, want ErrTriageDecided", err)
	}
	if _, err := s.RecordTriagePick(ctx, is.ID, r.ID, pick, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideTriage(ctx, is.ID, "perf", "ana", now); !errors.Is(err, ErrNotCandidate) {
		t.Fatalf("a stranger = %v, want ErrNotCandidate", err)
	}
	if _, err := s.DecideTriage(ctx, is.ID, "feature", " ", now); err == nil {
		t.Fatal("a decision without a decider was accepted")
	}
	d, err := s.DecideTriage(ctx, is.ID, "refactor", "ana", now)
	if err != nil || d.State != domain.TriageConfirmed || d.Workflow != "refactor" || d.DecidedBy != "ana" || d.DecidedAt == nil {
		t.Fatalf("confirm = %+v, %v", d, err)
	}
	// Until the run starts a person may still change an ended triage.
	d, err = s.DecideTriage(ctx, is.ID, "investigate", "bo", now)
	if err != nil || d.State != domain.TriageOverridden || d.Workflow != "investigate" || d.Picked != "refactor" || d.DecidedBy != "bo" {
		t.Fatalf("override = %+v, %v", d, err)
	}
	if got, _ := s.GetIssue(ctx, is.ID); got.Triage.State != domain.TriageOverridden || got.Triage.Workflow != "investigate" {
		t.Errorf("issue triage = %+v", got.Triage)
	}
	if waiting, _ := s.ListAwaitingTriage(ctx); len(waiting) != 0 {
		t.Errorf("a decided triage still awaits: %+v", waiting)
	}

	// Once the run has started the decision stands.
	if _, err := s.TransitionIssue(ctx, is.ID, domain.IssueReady, domain.IssueRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideTriage(ctx, is.ID, "feature", "ana", now); !errors.Is(err, ErrTriageDecided) {
		t.Fatalf("deciding after the run started = %v, want ErrTriageDecided", err)
	}
}

// M21 (D270): a triage that failed can be overridden by a person before the
// issue runs.
func TestDecideTriageAfterAFailure(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, r := triagingIssue(t, s)
	if _, err := s.FailTriage(ctx, is.ID, r.ID, "feature", "no model"); err != nil {
		t.Fatal(err)
	}
	d, err := s.DecideTriage(ctx, is.ID, "investigate", "ana", time.Now())
	if err != nil || d.State != domain.TriageOverridden || d.Workflow != "investigate" {
		t.Fatalf("override = %+v, %v", d, err)
	}
}

// M21 (D270): the scheduler reads the project's mode, the decision's state and
// whether a label names the workflow; a triage that says it runs while no run
// does counts as none.
func TestSchedulingStateTriage(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	if err := s.SetProjectTriageMode(ctx, p.ID, domain.TriageConfirm); err != nil {
		t.Fatal(err)
	}
	mk := func(labels ...string) domain.Issue {
		is, err := s.CreateIssue(ctx, NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "test", Labels: labels})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	plain, labelled, builtin := mk(), mk("factory", "Workflow:refactor"), mk("flag-cleanup")
	running := mk()
	r := mustRun(t, s, running.ID)
	if _, err := s.TransitionRun(ctx, r.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginTriage(ctx, running.ID, r.ID, triageCandidates); err != nil {
		t.Fatal(err)
	}

	state := func() map[uuid.UUID]domain.SchedIssue {
		issues, _, err := s.SchedulingState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[uuid.UUID]domain.SchedIssue{}
		for _, is := range issues {
			m[is.ID] = is
		}
		return m
	}
	got := state()
	if g := got[plain.ID]; g.TriageMode != domain.TriageConfirm || g.TriageLabelled || g.TriageState != "" || !g.NeedsTriage() {
		t.Errorf("plain = %+v", g)
	}
	if g := got[labelled.ID]; !g.TriageLabelled || g.NeedsTriage() {
		t.Errorf("workflow label = %+v", g)
	}
	if g := got[builtin.ID]; !g.TriageLabelled || g.NeedsTriage() {
		t.Errorf("a built-in workflow label = %+v", g)
	}
	if g := got[running.ID]; g.TriageState != domain.TriageRunning || g.NeedsTriage() {
		t.Errorf("running = %+v", g)
	}

	// The triage's workflow ended without recording a result: it counts as none.
	if _, err := s.TransitionRun(ctx, r.ID, domain.ExecRunning, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}
	if g := state()[running.ID]; g.TriageState != "" || !g.NeedsTriage() {
		t.Errorf("a lost triage = %+v", g)
	}
}
