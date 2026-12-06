package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// fakeStarter records starts and, like StartWorkflowRun, creates the issue's run.
type fakeStarter struct {
	s       *store.Store
	started []string
	inputs  []activities.IssueRunInput
	fail    map[string]bool
	refined []activities.IssueRunInput
	// triaged are the inputs of the triages started; candidates are what the
	// fake offers triage to choose among, and a single one means there is
	// nothing to pick (M21, D270).
	triaged    []activities.IssueRunInput
	candidates []domain.TriageCandidate
}

// StartTriage creates the triage's run and records the decision as running,
// like the Triage workflow's first Activity, unless there are fewer than two
// candidates.
func (f *fakeStarter) StartTriage(ctx context.Context, in activities.IssueRunInput) (bool, error) {
	if len(f.candidates) < 2 {
		return false, nil
	}
	f.triaged = append(f.triaged, in)
	id := uuid.MustParse(in.IssueID)
	run, err := f.s.CreateRun(ctx, store.NewRun{IssueID: id, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "triage@1",
		TemporalWorkflowID: "triage-" + in.IssueKey})
	if err != nil {
		return false, err
	}
	if _, err := f.s.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		return false, err
	}
	_, err = f.s.BeginTriage(ctx, id, run.ID, f.candidates)
	return err == nil, err
}

// StartRefinement creates the refinement's run and moves the issue to refining,
// like the Refine workflow's first Activity.
func (f *fakeStarter) StartRefinement(ctx context.Context, in activities.IssueRunInput) error {
	f.refined = append(f.refined, in)
	id := uuid.MustParse(in.IssueID)
	run, err := f.s.CreateRun(ctx, store.NewRun{IssueID: id, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "refine@1",
		TemporalWorkflowID: "refine-" + in.IssueKey})
	if err != nil {
		return err
	}
	if _, err := f.s.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		return err
	}
	_, err = f.s.TransitionIssue(ctx, id, domain.IssueDraft, domain.IssueRefining)
	return err
}

func (f *fakeStarter) StartIssueRun(ctx context.Context, in activities.IssueRunInput) error {
	if f.fail[in.IssueKey] {
		return errors.New("temporal unavailable")
	}
	f.started = append(f.started, in.IssueKey)
	f.inputs = append(f.inputs, in)
	id := uuid.MustParse(in.IssueID)
	if _, err := f.s.CreateRun(ctx, store.NewRun{IssueID: id, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1",
		TemporalWorkflowID: "issue-" + in.IssueKey}); err != nil {
		return err
	}
	_, err := f.s.TransitionIssue(ctx, id, domain.IssueReady, domain.IssueRunning)
	return err
}

// finish ends an issue's active run the way a successful Interpret does, and
// lets a person merge its change request.
func finish(t *testing.T, s *store.Store, is domain.Issue) {
	t.Helper()
	ctx := t.Context()
	run, err := s.GetActiveRunForIssue(ctx, is.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]domain.ExecStatus{{domain.ExecPending, domain.ExecRunning}, {domain.ExecRunning, domain.ExecSucceeded}} {
		if _, err := s.TransitionRun(ctx, run.ID, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range [][2]domain.IssueStatus{{domain.IssueRunning, domain.IssueAwaitingHuman}, {domain.IssueAwaitingHuman, domain.IssueMerged}} {
		if _, err := s.TransitionIssue(ctx, is.ID, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
}

// M5 done-when, end to end against the store: starting an epic runs its tasks in
// dependency order, one at a time with maxConcurrentIssues 1.
func TestSchedulerRunsAnEpic(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "o/r", "or")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(typ domain.IssueType, parent *domain.Issue) domain.Issue {
		in := store.NewIssue{ProjectID: p.ID, Type: typ, Title: string(typ), Status: domain.IssueReady, CreatedBy: "t",
			SourceRef: "https://github.com/o/r/issues/" + uuid.NewString()[:4]}
		if parent != nil {
			in.ParentID = &parent.ID
		}
		is, err := s.CreateIssue(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	epic := mk(domain.IssueEpic, nil)
	a, b, c := mk(domain.IssueTask, &epic), mk(domain.IssueTask, &epic), mk(domain.IssueTask, &epic)
	for _, e := range [][2]domain.Issue{{b, a}, {c, a}} {
		if err := s.AddIssueDependency(ctx, e[0].ID, e[1].ID); err != nil {
			t.Fatal(err)
		}
	}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main"}},
		Limit: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	pass := func() string {
		t.Helper()
		before := len(starter.started)
		if err := sch.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		return strings.Join(starter.started[before:], ",")
	}

	if got := pass(); got != "" {
		t.Fatalf("started %q before anyone asked", got)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	if got := pass(); got != a.Key {
		t.Fatalf("first pass started %q, want %s", got, a.Key)
	}
	if got := pass(); got != "" {
		t.Fatalf("started %q while %s runs", got, a.Key)
	}
	finish(t, s, a)
	if got := pass(); got != b.Key {
		t.Fatalf("after %s merged: started %q, want %s (one slot)", a.Key, got, b.Key)
	}
	finish(t, s, b)
	if got := pass(); got != c.Key {
		t.Fatalf("started %q, want %s", got, c.Key)
	}

	// The run input carries what the run needs.
	in := starter.inputs[0]
	if in.IssueID != a.ID.String() || in.Repo != "o/r" || in.BaseBranch != "main" || in.SourceURL != a.SourceRef || in.Title != a.Title {
		t.Errorf("run input = %+v", in)
	}
}

// triageFixture is a project with triage on, one requested ready issue and a
// scheduler whose fake starter offers three workflows.
func triageFixture(t *testing.T, mode string, labels ...string) (*store.Store, *Scheduler, *fakeStarter, domain.Issue) {
	t.Helper()
	s := storetest.New(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "o/r", "or")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectTriageMode(ctx, p.ID, mode); err != nil {
		t.Fatal(err)
	}
	is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t", Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{s: s, candidates: []domain.TriageCandidate{{Name: "feature", Description: "Build."}, {Name: "refactor", Description: "Restructure."}, {Name: "bug-fix", Description: "Fix."}}}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main"}},
		Limit: 2, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return s, sch, starter, is
}

// M21 (D270): with `triage: auto` the issue is triaged first and its run
// starts with the workflow triage picked.
func TestSchedulerTriageAutoRunsThePick(t *testing.T) {
	s, sch, starter, is := triageFixture(t, domain.TriageAuto)
	ctx := t.Context()
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 0 || len(starter.triaged) != 1 || starter.triaged[0].IssueKey != is.Key {
		t.Fatalf("first pass: started %v, triaged %d; want a triage and no run", starter.started, len(starter.triaged))
	}
	if err := sch.Pass(ctx); err != nil || len(starter.triaged) != 1 || len(starter.started) != 0 {
		t.Fatalf("while triage runs: err %v, started %v, triaged %d", err, starter.started, len(starter.triaged))
	}
	run, _ := s.GetActiveRunForIssue(ctx, is.ID)
	if _, err := s.RecordTriagePick(ctx, is.ID, run.ID, domain.TriagePick{Workflow: "refactor", Reason: "restructures"}, false); err != nil {
		t.Fatal(err)
	}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 1 || starter.inputs[0].Workflow != "refactor" || len(starter.triaged) != 1 {
		t.Fatalf("after the pick: started %v with workflow %q, triaged %d", starter.started, starter.inputs[0].Workflow, len(starter.triaged))
	}
}

// M21 (D270): with `triage: confirm` the issue waits for a person, and the run
// uses what they chose.
func TestSchedulerTriageConfirmWaitsForAPerson(t *testing.T) {
	for name, choice := range map[string]string{"confirmed": "refactor", "overridden": "bug-fix"} {
		t.Run(name, func(t *testing.T) {
			s, sch, starter, is := triageFixture(t, domain.TriageConfirm)
			ctx := t.Context()
			if err := sch.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			run, _ := s.GetActiveRunForIssue(ctx, is.ID)
			if _, err := s.RecordTriagePick(ctx, is.ID, run.ID, domain.TriagePick{Workflow: "refactor", Reason: "restructures"}, true); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := sch.Pass(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if len(starter.started) != 0 {
				t.Fatalf("started %v while the pick awaits a person", starter.started)
			}
			if _, err := s.DecideTriage(ctx, is.ID, choice, "ana", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := sch.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if len(starter.started) != 1 || starter.inputs[0].Workflow != choice {
				t.Fatalf("started %v with workflow %q, want %q", starter.started, starter.inputs[0].Workflow, choice)
			}
			got, _ := s.GetIssue(ctx, is.ID)
			if got.Triage.State != domain.TriageState(name) {
				t.Errorf("state = %s", got.Triage.State)
			}
		})
	}
}

// M21 (D270): no triage when the project has it off, a label names the
// workflow or the repository offers nothing to pick between; the run starts
// at once, and a `workflow:` label reaches the run as the labels it carries.
func TestSchedulerSkipsTriage(t *testing.T) {
	for name, tc := range map[string]struct {
		mode       string
		labels     []string
		candidates int
	}{
		"off":                    {mode: domain.TriageOff, candidates: 3},
		"a workflow label":       {mode: domain.TriageConfirm, labels: []string{"factory", "workflow:refactor"}, candidates: 3},
		"a built-in label":       {mode: domain.TriageAuto, labels: []string{"flag-cleanup"}, candidates: 3},
		"one candidate":          {mode: domain.TriageAuto, candidates: 1},
		"none to choose between": {mode: domain.TriageConfirm, candidates: 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, sch, starter, is := triageFixture(t, tc.mode, tc.labels...)
			starter.candidates = starter.candidates[:tc.candidates]
			if err := sch.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(starter.started) != 1 || len(starter.triaged) != 0 || starter.inputs[0].Workflow != "" {
				t.Fatalf("started %v, triaged %d, workflow %q; want the run at once with no pick", starter.started, len(starter.triaged), starter.inputs[0].Workflow)
			}
			if got, _ := s.GetIssue(t.Context(), is.ID); got.Triage != nil {
				t.Errorf("triage = %+v, want none", got.Triage)
			}
			if len(tc.labels) > 0 && !slices.Equal(starter.inputs[0].Labels, tc.labels) {
				t.Errorf("run labels = %v, want %v", starter.inputs[0].Labels, tc.labels)
			}
		})
	}
}

// M21 (D270): a failed triage never holds the issue: it runs the workflow
// triage recorded as its fallback; a retried issue reuses the decision and is
// not triaged again.
func TestSchedulerFailedTriageAndRetryReuseTheDecision(t *testing.T) {
	s, sch, starter, is := triageFixture(t, domain.TriageAuto)
	ctx := t.Context()
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	run, _ := s.GetActiveRunForIssue(ctx, is.ID)
	if _, err := s.FailTriage(ctx, is.ID, run.ID, "feature", "the session failed"); err != nil {
		t.Fatal(err)
	}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 1 || starter.inputs[0].Workflow != "feature" {
		t.Fatalf("started %v with workflow %q, want the fallback", starter.started, starter.inputs[0].Workflow)
	}

	// The run fails and a person retries: the same decision, no new triage.
	finishRun := func(to domain.ExecStatus) {
		r, err := s.GetActiveRunForIssue(ctx, is.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range [][2]domain.ExecStatus{{domain.ExecPending, domain.ExecRunning}, {domain.ExecRunning, to}} {
			if _, err := s.TransitionRun(ctx, r.ID, step[0], step[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	finishRun(domain.ExecFailed)
	if _, err := s.TransitionIssue(ctx, is.ID, domain.IssueRunning, domain.IssueFailed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryIssue(ctx, is.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 2 || starter.inputs[1].Workflow != "feature" || len(starter.triaged) != 1 {
		t.Fatalf("retry: started %v, workflow %q, triaged %d; want the same decision reused", starter.started, starter.inputs[1].Workflow, len(starter.triaged))
	}
}

// With two slots, independent tasks start together.
func TestSchedulerRunsIndependentIssuesInParallel(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	var ids []uuid.UUID
	for range 3 {
		is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, is.ID)
	}
	if _, err := s.RequestIssueStart(ctx, ids, "ana"); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main"}},
		Limit: 2, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 2 {
		t.Fatalf("started %v, want two of three", starter.started)
	}
}

// A failed start holds no slot and is tried again; an unconfigured project is reported.
func TestSchedulerStartFailures(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	other, _ := s.CreateProject(ctx, "x/y", "xy")
	is, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t"})
	stray, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: other.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t"})
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID, stray.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{s: s, fail: map[string]bool{is.Key: true}}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r"}},
		Limit: 5, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := sch.Pass(ctx)
	if err == nil || !strings.Contains(err.Error(), "temporal unavailable") || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("err = %v", err)
	}
	starter.fail = nil
	if err := sch.Pass(ctx); err == nil || !strings.Contains(err.Error(), stray.Key) {
		t.Fatalf("second pass err = %v, want only the unconfigured project", err)
	}
	if len(starter.started) != 1 || starter.started[0] != is.Key {
		t.Fatalf("started %v, want %s on the retry", starter.started, is.Key)
	}
}

// M5.1: an issue started through a request on an ancestor logs that ancestor's
// requester and the issue the request was made on.
func TestSchedulerLogsRequesterThroughParent(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	epic, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueEpic, Title: "e", Status: domain.IssueReady, CreatedBy: "t"})
	story, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueStory, Title: "s", Status: domain.IssueReady, CreatedBy: "t", ParentID: &epic.ID})
	task, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t", ParentID: &story.ID})
	direct, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "d", Status: domain.IssueReady, CreatedBy: "t"})
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{epic.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{direct.ID}, "bo"); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	sch := &Scheduler{Store: s, Starter: &fakeStarter{s: s}, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r"}},
		Limit: 5, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	started := map[string]string{}
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, `msg="issue started"`) {
			for _, k := range []string{task.Key, direct.Key} {
				if strings.Contains(line, "issue="+k+" ") {
					started[k] = line
				}
			}
		}
	}
	for _, c := range []struct{ key, want, notWant string }{
		{task.Key, "requested_by=ana requested_via=" + epic.Key, ""},
		{direct.Key, "requested_by=bo", "requested_via"},
	} {
		line := started[c.key]
		if !strings.Contains(line, c.want) || (c.notWant != "" && strings.Contains(line, c.notWant)) {
			t.Errorf("%s: log line = %q, want %q", c.key, line, c.want)
		}
	}
}

// D63: starting an issue that likely overlaps one in flight logs a warning and
// still starts it.
func TestSchedulerWarnsAboutOverlap(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	busy, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueAwaitingHuman, CreatedBy: "t"})
	if err := s.SetIssueChangedPaths(ctx, busy.ID, []string{"internal/api/issues.go"}); err != nil {
		t.Fatal(err)
	}
	next, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: domain.IssueReady, CreatedBy: "t",
		FileHints: []string{"internal/api/schedule.go"}})
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{next.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r"}},
		Limit: 1, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.started) != 1 {
		t.Fatalf("started %v; a warning does not hold the issue back", starter.started)
	}
	if out := logs.String(); !strings.Contains(out, "likely overlaps") || !strings.Contains(out, "with="+busy.Key) || !strings.Contains(out, "internal/api") {
		t.Errorf("logs = %s", out)
	}
}

// D64, D66: a requested draft whose spec needs no approval becomes ready and
// starts in the same pass; one that needs approval is refined first, waits for a
// person while its refined spec is pending, and starts once approved.
func TestSchedulerSpecApproval(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	plain, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t"})
	gated, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t",
		Labels: []string{"needs-spec-approval"}})
	if _, err := s.RejectSpec(ctx, gated.ID, "name the endpoint"); err != nil { // an earlier rejection
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{plain.ID, gated.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r"}},
		Limit: 5, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	pass := func() {
		t.Helper()
		if err := sch.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if strings.Join(starter.started, ",") != plain.Key {
		t.Fatalf("started %v, want only %s", starter.started, plain.Key)
	}
	if len(starter.refined) != 1 || starter.refined[0].IssueKey != gated.Key || starter.refined[0].SpecFeedback != "name the endpoint" {
		t.Fatalf("refined %+v, want %s with the earlier feedback", starter.refined, gated.Key)
	}

	// While the refiner works, and while its spec waits for a person, nothing more happens.
	pass()
	run, err := s.GetActiveRunForIssue(ctx, gated.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRefinement(ctx, gated.ID, run.ID, domain.RefinedSpec{Spec: "GET /search", AcceptanceCriteria: []string{"returns matches"}}); err != nil {
		t.Fatal(err)
	}
	pass()
	if len(starter.refined) != 1 || len(starter.started) != 1 {
		t.Fatalf("refined %d, started %v; want nothing new before approval", len(starter.refined), starter.started)
	}
	if _, err := s.ApproveSpec(ctx, gated.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	pass()
	if len(starter.started) != 2 || starter.started[1] != gated.Key || starter.inputs[1].Spec != "GET /search" {
		t.Fatalf("started %v (spec %q), want %s with its approved spec", starter.started, starter.inputs[len(starter.inputs)-1].Spec, gated.Key)
	}
	// M6 (D92): the run gets the issue's labels, which override project settings.
	if !slices.Contains(starter.inputs[1].Labels, "needs-spec-approval") || starter.inputs[1].Type != "task" {
		t.Errorf("labels = %v, type %q", starter.inputs[1].Labels, starter.inputs[1].Type)
	}
}

// D159: the run input carries the issue's flag, which the coder and the
// reviewer are told.
func TestSchedulerPassesTheIssuesFlag(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "o/r", "or")
	if err != nil {
		t.Fatal(err)
	}
	is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "Redesign", Status: domain.IssueReady,
		CreatedBy: "t", Spec: "Flag: new-ui\nRedesign the shelf."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main"}},
		Limit: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.inputs) != 1 || starter.inputs[0].Flag != "new-ui" {
		t.Fatalf("run inputs = %+v, want the flag new-ui", starter.inputs)
	}
}

// M15 (D175): the run of an issue of a project with several repositories gets
// them all, in the project's order; its refinement and a single-repository
// project's run get none.
func TestSchedulerPassesTheProjectsRepositories(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "o/r", "or")
	multi, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t"})
	gated, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", Labels: []string{"needs-spec-approval"}})
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{multi.ID, gated.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	repos := []activities.RepoRef{{FullName: "o/mobile", BaseBranch: "develop"}, {FullName: "o/r", BaseBranch: "main", Primary: true}}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main", Repos: repos}},
		Limit: 5, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.inputs) != 1 || !slices.Equal(starter.inputs[0].Repos, repos) || starter.inputs[0].Repo != "o/r" {
		t.Fatalf("run inputs = %+v, want the repositories in order with the primary's repo", starter.inputs)
	}
	if len(starter.refined) != 1 || starter.refined[0].Repos != nil {
		t.Errorf("refinement inputs = %+v, want none: the spec is written in the primary", starter.refined)
	}

	// One repository: no list, so the run is the single-repository one it always was.
	one := &fakeStarter{s: s}
	single, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t"})
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{single.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	sch.Starter, sch.Projects = one, map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main", Repos: repos[1:]}}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(one.inputs) != 1 || one.inputs[0].Repos != nil {
		t.Errorf("run inputs = %+v, want no repositories", one.inputs)
	}
}

// M15.1 (D189): an issue that names a repository of its project runs in it
// alone, on its base branch, in a project of several repositories too; its
// refinement stays in the primary, and an issue naming none keeps its run.
func TestSchedulerRunsAnIssueInItsRepository(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	conn, err := s.CreateGitConnection(ctx, store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CredentialHint: "ghp_..."})
	if err != nil {
		t.Fatal(err)
	}
	primary, err := s.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "o/r", ProjectKeyPrefix: "or"})
	if err != nil {
		t.Fatal(err)
	}
	mobile, err := s.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "o/mobile", BaseBranch: "develop",
		ProjectName: "o/mobile", ProjectKeyPrefix: "mob"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.GetProject(ctx, primary.Projects[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkRepositoryToProject(ctx, p.ID, mobile.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	sub, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", Spec: "Repo: o/mobile"})
	plain, _ := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t"})
	if sub.RepositoryID == nil || *sub.RepositoryID != mobile.ID {
		t.Fatalf("the issue's repository = %v", sub.RepositoryID)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{sub.ID, plain.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	repos := []activities.RepoRef{{FullName: "o/r", BaseBranch: "main", Primary: true}, {FullName: "o/mobile", BaseBranch: "develop"}}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main", Repos: repos}},
		Limit: 5, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]activities.IssueRunInput{}
	for _, in := range starter.inputs {
		byKey[in.IssueKey] = in
	}
	if got := byKey[sub.Key]; got.Repo != "o/mobile" || got.BaseBranch != "develop" || got.Repos != nil || got.PrimaryRepo != "o/r" || got.PrimaryBaseBranch != "main" {
		t.Errorf("sub-issue run = %+v, want a single-repository run in o/mobile on develop with the primary o/r for the project's settings", got)
	}
	if got := byKey[plain.Key]; got.Repo != "o/r" || !slices.Equal(got.Repos, repos) || got.PrimaryRepo != "" {
		t.Errorf("issue with no repository = %+v, want the project's repositories as before", got)
	}
}

// D195: an issue whose text came to name a repository its project does not
// link after the start was asked fails with the reason, instead of running in
// the primary; nothing starts.
func TestSchedulerFailsAnIssueNamingAnUnlinkedRepository(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "o/r", "or")
	if err != nil {
		t.Fatal(err)
	}
	is, err := s.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", CreatedBy: "t", Spec: "Build it."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestIssueStart(ctx, []uuid.UUID{is.ID}, "ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionIssue(ctx, is.ID, domain.IssueDraft, domain.IssueReady); err != nil {
		t.Fatal(err)
	}
	// The text changes after the start was asked.
	if _, _, err := s.EditSpecCopy(ctx, is.ID, "Build it.\n\nRepo: o/web\n", "ana"); err != nil {
		t.Fatal(err)
	}
	starter := &fakeStarter{s: s}
	sch := &Scheduler{Store: s, Starter: starter, Projects: map[uuid.UUID]Project{p.ID: {Repo: "o/r", BaseBranch: "main"}},
		Limit: 5, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := sch.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starter.inputs) != 0 {
		t.Errorf("started %+v, want no run in the primary", starter.inputs)
	}
	got, err := s.GetIssue(ctx, is.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.IssueFailed || !strings.Contains(got.SpecFeedback, `"o/web"`) {
		t.Errorf("issue = %s, reason %q; want failed, naming o/web", got.Status, got.SpecFeedback)
	}
}
