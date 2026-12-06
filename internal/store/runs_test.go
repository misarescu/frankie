package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// A retry/rerun creates a new Run; an issue never has two active Runs.
func TestOneActiveRunPerIssue(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	ctx := t.Context()

	first := mustRun(t, s, is.ID)
	if first.Status != domain.ExecPending || len(first.LoopCounts) != 0 {
		t.Fatalf("new run = %+v", first)
	}
	_, err := s.CreateRun(ctx, NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{}`),
		WorkflowVersion: "1", TemporalWorkflowID: "wf-" + uuid.NewString()})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("second active run: err = %v, want ErrConflict", err)
	}
	active, err := s.GetActiveRunForIssue(ctx, is.ID)
	if err != nil || active.ID != first.ID {
		t.Fatalf("GetActiveRunForIssue = %v, %v", active.ID, err)
	}

	if _, err := s.TransitionRun(ctx, first.ID, domain.ExecPending, domain.ExecFailed); err != nil {
		t.Fatalf("fail first run: %v", err)
	}
	if _, err := s.GetActiveRunForIssue(ctx, is.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("active run after failure: err = %v, want ErrNotFound", err)
	}
	second := mustRun(t, s, is.ID)
	if second.ID == first.ID {
		t.Fatal("retry reused the Run")
	}
}

func TestCreateRunRejectsInvalidSnapshot(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	_, err := s.CreateRun(t.Context(), NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{not json`),
		WorkflowVersion: "1", TemporalWorkflowID: "wf"})
	if err == nil {
		t.Fatal("CreateRun accepted an invalid snapshot")
	}
}

func TestRunTimestamps(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	ctx := t.Context()

	if r.StartedAt != nil || r.FinishedAt != nil {
		t.Fatalf("pending run has timestamps: %+v", r)
	}
	r, err := s.TransitionRun(ctx, r.ID, domain.ExecPending, domain.ExecRunning)
	if err != nil || r.StartedAt == nil || r.FinishedAt != nil {
		t.Fatalf("running: %+v, %v", r, err)
	}
	r, err = s.TransitionRun(ctx, r.ID, domain.ExecRunning, domain.ExecSucceeded)
	if err != nil || r.FinishedAt == nil || r.FinishedAt.Before(*r.StartedAt) {
		t.Fatalf("succeeded: %+v, %v", r, err)
	}
}

// FR-WF-7: every step transition updates StepRun and emits an Event.
// FR-OB-2: a run's stream replays in order and can be resumed from a cursor.
func TestStepTransitionsEmitOrderedReplayableEvents(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	ctx := t.Context()

	sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatalf("CreateStepRun: %v", err)
	}
	if _, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate attempt: err = %v, want ErrConflict", err)
	}
	if _, err := s.TransitionStepRun(ctx, sr.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatalf("step -> running: %v", err)
	}
	if _, err := s.AppendEvent(ctx, NewEvent{RunID: &r.ID, StepRunID: &sr.ID, Type: domain.EventAssistantMessage,
		Payload: json.RawMessage(`{"text":"hello"}`)}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if _, err := s.SetStepRunCommit(ctx, sr.ID, "abc123"); err != nil {
		t.Fatalf("SetStepRunCommit: %v", err)
	}
	done, err := s.TransitionStepRun(ctx, sr.ID, domain.ExecRunning, domain.ExecSucceeded)
	if err != nil || done.CommitSHA != "abc123" || done.FinishedAt == nil {
		t.Fatalf("step -> succeeded: %+v, %v", done, err)
	}
	// A retried Activity repeating the last transition must not duplicate events.
	if _, err := s.TransitionStepRun(ctx, sr.ID, domain.ExecRunning, domain.ExecSucceeded); err != nil {
		t.Fatalf("repeat transition: %v", err)
	}

	all, err := s.ListRunEvents(ctx, r.ID, 0, 100)
	if err != nil {
		t.Fatalf("ListRunEvents: %v", err)
	}
	wantTypes := []domain.EventType{domain.EventStateChange, domain.EventAssistantMessage, domain.EventStateChange}
	if len(all) != len(wantTypes) {
		t.Fatalf("got %d events, want %d: %+v", len(all), len(wantTypes), all)
	}
	for i, e := range all {
		if e.Type != wantTypes[i] {
			t.Errorf("event %d type = %s, want %s", i, e.Type, wantTypes[i])
		}
		if i > 0 && e.Seq <= all[i-1].Seq {
			t.Errorf("event %d seq %d not after %d", i, e.Seq, all[i-1].Seq)
		}
		if e.StepRunID == nil || *e.StepRunID != sr.ID {
			t.Errorf("event %d not linked to the step run", i)
		}
	}
	var change domain.StateChange
	if err := json.Unmarshal(all[2].Payload, &change); err != nil {
		t.Fatalf("decode state change: %v", err)
	}
	if change != (domain.StateChange{Entity: "step_run", ID: sr.ID, From: "running", To: "succeeded"}) {
		t.Errorf("state change = %+v", change)
	}

	resumed, err := s.ListRunEvents(ctx, r.ID, all[0].Seq, 1)
	if err != nil || len(resumed) != 1 || resumed[0].ID != all[1].ID {
		t.Fatalf("resume after seq %d = %+v, %v; want event %v", all[0].Seq, resumed, err, all[1].ID)
	}
}

func TestRunValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	r := mustRun(t, s, mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning).ID)

	if _, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "x", Attempt: 0, Kind: domain.StepGate}); err == nil {
		t.Error("CreateStepRun accepted attempt 0")
	}
	if _, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "x", Attempt: 1, Kind: "deploy"}); err == nil {
		t.Error("CreateStepRun accepted unknown kind")
	}
	if _, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "", Attempt: 1, Kind: domain.StepAgent}); err == nil {
		t.Error("CreateStepRun accepted an empty step id")
	}
	if _, err := s.GetRun(ctx, domain.NewID()); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRun(unknown) err = %v, want ErrNotFound", err)
	}
	if _, err := s.TransitionRun(ctx, r.ID, domain.ExecSucceeded, domain.ExecRunning); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Errorf("TransitionRun(succeeded -> running) err = %v, want ErrInvalidTransition", err)
	}
}

// Reruns of an issue reuse its workflow ID; each execution is its own Run.
func TestRunsShareWorkflowIDButNotTemporalRunID(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	first, err := s.CreateRun(ctx, NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1",
		TemporalWorkflowID: "issue-p-1", TemporalRunID: "exec-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionRun(ctx, first.ID, domain.ExecPending, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateRun(ctx, NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1",
		TemporalWorkflowID: "issue-p-1", TemporalRunID: "exec-2"})
	if err != nil {
		t.Fatalf("rerun with the same workflow ID: %v", err)
	}
	got, err := s.GetRunByTemporalRunID(ctx, "exec-2")
	if err != nil || got.ID != second.ID || got.TemporalRunID != "exec-2" {
		t.Fatalf("GetRunByTemporalRunID = %+v, %v", got, err)
	}
	if _, err := s.CreateRun(ctx, NewRun{IssueID: mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning).ID,
		WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1", TemporalWorkflowID: "x", TemporalRunID: "exec-2"}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate temporal run id: err = %v, want ErrConflict", err)
	}
	if _, err := s.GetRunByTemporalRunID(ctx, "exec-404"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run id: err = %v", err)
	}
}

func TestListRecentRuns(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	runs, err := s.ListRecentRuns(t.Context(), 10)
	if err != nil || len(runs) != 1 || runs[0].ID != r.ID || runs[0].IssueKey != is.Key || runs[0].IssueTitle != is.Title || runs[0].ReleaseID != nil {
		t.Fatalf("runs = %+v, %v", runs, err)
	}

	// D129, D130: a release run is listed with its release, without an issue.
	rel := mustRelease(t, s, is.ProjectID, "m1")
	rr, err := s.CreateRun(t.Context(), NewRun{ReleaseID: rel.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "release-agent",
		TemporalWorkflowID: "release/" + releaseRepo})
	if err != nil {
		t.Fatal(err)
	}
	runs, err = s.ListRecentRuns(t.Context(), 10)
	if err != nil || len(runs) != 2 || runs[0].ID != rr.ID || runs[0].IssueKey != "" || runs[0].ReleaseID == nil ||
		*runs[0].ReleaseID != rel.ID || runs[0].ReleaseSHA != "m1" || runs[0].ReleaseVersion != "" {
		t.Fatalf("runs = %+v, %v; want the release run first", runs, err)
	}
}

// M15.2, D187: a run belongs to the project of its issue or release, and a
// preview check's run to every project that links its repository; the list
// for a person who sees some projects holds the runs of those.
func TestRunProjects_M15_2(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	f := newTwoRepoProject(t, s)
	other := newProjectWithRepo(t, s, f, "acme/gateway", "gw")
	if _, err := s.LinkRepositoryToProject(ctx, other.ID, f.primary, "root"); err != nil {
		t.Fatal(err)
	}
	is := mustIssue(t, s, f.project.ID, domain.IssueRunning)
	issueRun := mustRun(t, s, is.ID)
	otherIssue := mustIssue(t, s, other.ID, domain.IssueRunning)
	otherRun := mustRun(t, s, otherIssue.ID)
	rel := mustRelease(t, s, other.ID, "m1")
	releaseRun, err := s.CreateRun(ctx, NewRun{ReleaseID: rel.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "release-agent",
		TemporalWorkflowID: "release/" + releaseRepo})
	if err != nil {
		t.Fatal(err)
	}
	check, err := s.UpsertPreviewCheck(ctx, NewPreviewCheck{Repo: "acme/app", Number: 7, ChangeRequestURL: "u", Title: "t", Branch: "b", BaseBranch: "main", HeadSHA: "h", TemporalWorkflowID: "pc-1"})
	if err != nil {
		t.Fatal(err)
	}
	checkRun, err := s.PreviewCheckRun(ctx, NewRun{PreviewCheckID: check.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "preview", TemporalWorkflowID: "pc-1"})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.RunProjects(ctx, issueRun.ID, otherRun.ID, releaseRun.ID, checkRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID][]uuid.UUID{
		issueRun.ID:   {f.project.ID},
		otherRun.ID:   {other.ID},
		releaseRun.ID: {other.ID},
	} {
		if !reflect.DeepEqual(got[id], want) {
			t.Errorf("projects of %s = %v, want %v", id, got[id], want)
		}
	}
	if len(got[checkRun.ID]) != 2 {
		t.Errorf("projects of the preview check's run = %v, want the two that link acme/app", got[checkRun.ID])
	}

	runs, err := s.ListRecentRunsIn(ctx, []uuid.UUID{f.project.ID}, 10)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[uuid.UUID]bool{}
	for _, r := range runs {
		ids[r.ID] = true
	}
	if len(ids) != 2 || !ids[issueRun.ID] || !ids[checkRun.ID] {
		t.Errorf("runs in the first project = %v, want its issue run and the preview check's", ids)
	}
}

// D143: one run reads as the run list lists it; an unknown one is not found.
func TestGetRunSummary(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	rel := mustRelease(t, s, is.ProjectID, "m1")
	rr, err := s.CreateRun(ctx, NewRun{ReleaseID: rel.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "release-agent",
		TemporalWorkflowID: "release/" + releaseRepo})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := s.ListRecentRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range listed {
		got, err := s.GetRunSummary(ctx, want.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("GetRunSummary(%s) = %+v, %v; want %+v", want.ID, got, err, want)
		}
	}
	if len(listed) != 2 || listed[0].ID != rr.ID || listed[1].ID != r.ID {
		t.Fatalf("listed = %+v; want the release run and the issue run", listed)
	}
	if _, err := s.GetRunSummary(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run: err = %v, want ErrNotFound", err)
	}
}

func TestSetRunLoopCount(t *testing.T) {
	s := newTestStore(t)
	run := mustRun(t, s, mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning).ID)
	ctx := t.Context()
	for _, step := range []struct {
		id    string
		loops int
	}{{"checks", 1}, {"review", 1}, {"checks", 2}, {"checks", 2}} {
		if _, err := s.SetRunLoopCount(ctx, run.ID, step.id, step.loops); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.LoopCounts) != 2 || got.LoopCounts["checks"] != 2 || got.LoopCounts["review"] != 1 {
		t.Fatalf("loop counts = %v", got.LoopCounts)
	}
	if _, err := s.SetRunLoopCount(ctx, uuid.New(), "checks", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run: err = %v, want ErrNotFound", err)
	}
	if _, err := s.SetRunLoopCount(ctx, run.ID, "", 1); err == nil {
		t.Fatal("empty step id accepted")
	}
}

// D53: a session's usage adds up on its StepRun, its run and its issue,
// across the issue's runs.
func TestStepRunUsageAddsUpPerRunAndIssue(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	is := mustIssue(t, s, p.ID, domain.IssueRunning)
	other := mustIssue(t, s, p.ID, domain.IssueRunning)
	step := func(run domain.Run, id string) domain.StepRun {
		t.Helper()
		sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: id, Attempt: 1, Kind: domain.StepAgent})
		if err != nil {
			t.Fatal(err)
		}
		return sr
	}
	first := mustRun(t, s, is.ID)
	impl := step(first, "implement")
	for _, u := range []domain.Usage{{CostUSD: 0.25, InputTokens: 1000, OutputTokens: 100}, {CostUSD: 0.5, InputTokens: 2000, OutputTokens: 50}} {
		if _, err := s.AddStepRunUsage(ctx, impl.ID, u); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetStepRun(ctx, impl.ID)
	if err != nil || got.Usage != (domain.Usage{CostUSD: 0.75, InputTokens: 3000, OutputTokens: 150}) {
		t.Fatalf("usage = %+v, %v", got.Usage, err)
	}
	if _, err := s.TransitionRun(ctx, first.ID, domain.ExecPending, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}
	rerun := mustRun(t, s, is.ID)
	if _, err := s.AddStepRunUsage(ctx, step(rerun, "implement").ID, domain.Usage{CostUSD: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddStepRunUsage(ctx, step(mustRun(t, s, other.ID), "implement").ID, domain.Usage{CostUSD: 9}); err != nil {
		t.Fatal(err)
	}
	if spent, err := s.IssueSpend(ctx, is.ID); err != nil || spent != 1.75 {
		t.Errorf("issue spend = %v, %v; want 1.75 over both runs, not the other issue's", spent, err)
	}
	runs, err := s.ListRecentRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	costs := map[uuid.UUID]float64{}
	for _, r := range runs {
		costs[r.ID] = r.CostUSD
	}
	if costs[first.ID] != 0.75 || costs[rerun.ID] != 1 {
		t.Errorf("run costs = %v", costs)
	}
	if _, err := s.AddStepRunUsage(ctx, impl.ID, domain.Usage{CostUSD: -5}); err == nil {
		t.Error("a negative cost was accepted")
	}
}

// M5.1: a run's steps report what they wait for from a person, until it is given.
func TestListRunWaits(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	run, _, agent := runningAgentStep(t, s)
	gate, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "protected-changes", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenApproval(ctx, NewApproval{StepRunID: gate.ID, Reason: "protected paths changed", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenQuestion(ctx, NewQuestion{StepRunID: agent.ID, QuestionID: "q1", Question: "Which port?"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListRunWaits(ctx, run.ID)
	if err != nil || len(got) != 2 || got[gate.ID] != WaitsForApproval || got[agent.ID] != WaitsForAnswer {
		t.Fatalf("waits = %v, %v; want the gate waiting for an approval and the agent for an answer", got, err)
	}
	if _, err := s.DecideApproval(ctx, gate.ID, domain.ApprovalApproved, "ana", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerQuestion(ctx, agent.ID, "q1", "8080", "ana"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListRunWaits(ctx, run.ID); err != nil || len(got) != 0 {
		t.Errorf("after the decision and the answer: waits = %v, %v; want none", got, err)
	}
}

// M6 (D93): a step waits for its image while the newest build event on it
// says building, and no longer once the build ended or the step did.
func TestListRunWaitsForImages(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	run, _, agent := runningAgentStep(t, s)
	gate, _ := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "checks", Attempt: 1, Kind: domain.StepGate})
	build := func(step uuid.UUID, image, status string) {
		t.Helper()
		raw, _ := json.Marshal(domain.ImageBuild{Image: image, Repository: image + "/o/r", Tag: "t", Status: status})
		if _, err := s.AppendEvent(ctx, NewEvent{RunID: &run.ID, StepRunID: &step, Ts: time.Now(), Type: domain.EventImageBuild, Payload: raw}); err != nil {
			t.Fatal(err)
		}
	}
	build(agent.ID, "toolchain", domain.ImageBuilding)
	build(gate.ID, "toolchain", domain.ImageBuilding)
	build(gate.ID, "toolchain", domain.ImageBuilt)
	build(gate.ID, "dependencies", domain.ImageBuilding)
	got, err := s.ListRunWaits(ctx, run.ID)
	if err != nil || got[agent.ID] != WaitsForToolchainImage || got[gate.ID] != WaitsForDependencies {
		t.Fatalf("waits = %v, %v", got, err)
	}
	build(agent.ID, "toolchain", domain.ImageFailed)
	if _, err := s.TransitionStepRun(ctx, gate.ID, domain.ExecPending, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListRunWaits(ctx, run.ID); err != nil || len(got) != 0 {
		t.Errorf("after the build failed and the gate ended: %v, %v", got, err)
	}
}

// M7 (D129): a release's agent runs belong to the release, not an issue;
// their spend adds up per release, and they stay out of issue run lists.
func TestReleaseRuns(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	rel := mustRelease(t, s, p.ID, "r1")
	other := mustRelease(t, s, p.ID, "r2")
	newRun := func(rel domain.Release) domain.Run {
		t.Helper()
		r, err := s.CreateRun(ctx, NewRun{ReleaseID: rel.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "release-agent",
			TemporalWorkflowID: "release/" + releaseRepo})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first, second := newRun(rel), newRun(rel)
	if first.ReleaseID != rel.ID || first.IssueID != uuid.Nil || first.TemporalRunID != "" {
		t.Fatalf("release run = %+v", first)
	}
	for _, u := range []struct {
		run  domain.Run
		cost float64
	}{{first, 0.2}, {second, 0.3}, {newRun(other), 5}} {
		sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: u.run.ID, StepID: "notes", Attempt: 1, Kind: domain.StepAgent})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddStepRunUsage(ctx, sr.ID, domain.Usage{CostUSD: u.cost}); err != nil {
			t.Fatal(err)
		}
	}
	if spent, err := s.ReleaseSpend(ctx, rel.ID); err != nil || spent != 0.5 {
		t.Errorf("release spend = %v, %v; want 0.5, not the other release's", spent, err)
	}
	runs, err := s.ListReleaseRuns(ctx, rel.ID)
	if err != nil || len(runs) != 2 || runs[0].ID != second.ID || runs[1].ID != first.ID {
		t.Errorf("ListReleaseRuns = %+v, %v", runs, err)
	}
	// D130: the run list shows release runs with their release.
	recent, err := s.ListRecentRuns(ctx, 10)
	if err != nil || len(recent) != 3 || recent[0].ReleaseID == nil || recent[0].IssueKey != "" {
		t.Errorf("recent runs = %+v, %v; want the three release runs", recent, err)
	}

	is := mustIssue(t, s, p.ID, domain.IssueRunning)
	for name, in := range map[string]NewRun{
		"neither": {},
		"both":    {IssueID: is.ID, ReleaseID: rel.ID},
	} {
		in.WorkflowSnapshot, in.WorkflowVersion, in.TemporalWorkflowID = json.RawMessage(`{}`), "1", "wf"
		if _, err := s.CreateRun(ctx, in); err == nil {
			t.Errorf("%s: a run of %s was created", name, name)
		}
	}
}

// M8 (D139): a release's gate and its agent's notes session ask for the
// release's run at the same time; they get one run between them.
func TestReleaseRunCreatedOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	for r := range 10 {
		rel := mustRelease(t, s, p.ID, fmt.Sprintf("r%d", r))
		in := NewRun{ReleaseID: rel.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "release-agent",
			TemporalWorkflowID: "release/" + releaseRepo}
		ids := make([]uuid.UUID, 16)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				run, err := s.ReleaseRun(ctx, in)
				if err != nil {
					t.Error(err)
					return
				}
				ids[i] = run.ID
			})
		}
		wg.Wait()
		if runs, err := s.ListReleaseRuns(ctx, rel.ID); err != nil || len(runs) != 1 {
			t.Fatalf("release %d: %d runs, %v; want 1", r, len(runs), err)
		}
		for _, id := range ids[1:] {
			if id != ids[0] {
				t.Fatalf("release %d: runs = %v; want one", r, ids)
			}
		}
	}
	_, err := s.ReleaseRun(ctx, NewRun{ReleaseID: domain.NewID(), WorkflowSnapshot: json.RawMessage(`{}`),
		WorkflowVersion: "release-agent", TemporalWorkflowID: "release/" + releaseRepo})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown release: %v; want ErrNotFound", err)
	}
}

// M21 (D275): an agent step records its role, its pod's times and what its
// pod used; steps without a measurement read back with none.
func TestStepRunRecordsStartupAndResources(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	ctx := t.Context()
	sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: "implement", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if sr.Role != "" || sr.Resources != nil || sr.Startup != (domain.StepStartup{}) {
		t.Fatalf("new step = %+v, want nothing recorded", sr)
	}

	created := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	scheduled, ready := created.Add(2*time.Second), created.Add(41*time.Second)
	got, err := s.SetStepRunStartup(ctx, sr.ID, StepStartupRecord{Role: "coder", PodCreatedAt: &created, PodScheduledAt: &scheduled, PodReadyAt: &ready})
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != "coder" || !got.Startup.PodCreatedAt.Equal(created) || !got.Startup.PodScheduledAt.Equal(scheduled) || !got.Startup.PodReadyAt.Equal(ready) {
		t.Fatalf("startup = %+v role %q", got.Startup, got.Role)
	}
	// A repeat with nothing new keeps what is there.
	if got, err = s.SetStepRunStartup(ctx, sr.ID, StepStartupRecord{}); err != nil || got.Role != "coder" || got.Startup.PodReadyAt == nil {
		t.Fatalf("empty record changed the step: %+v, %v", got, err)
	}

	first := ready.Add(9 * time.Second)
	if got, err = s.SetStepRunFirstOutput(ctx, sr.ID, first); err != nil || !got.Startup.FirstOutputAt.Equal(first) {
		t.Fatalf("first output = %+v, %v", got.Startup, err)
	}
	// The first one stays.
	if got, err = s.SetStepRunFirstOutput(ctx, sr.ID, first.Add(time.Minute)); err != nil || !got.Startup.FirstOutputAt.Equal(first) {
		t.Fatalf("second first output moved it: %+v, %v", got.Startup, err)
	}

	want := domain.StepResources{PeakMemoryBytes: 2 << 30, CPUSeconds: 412.5, PeakCPUMillicores: 1830}
	if got, err = s.SetStepRunResources(ctx, sr.ID, want); err != nil || got.Resources == nil || *got.Resources != want {
		t.Fatalf("resources = %+v, %v", got.Resources, err)
	}
	// A measure the runner could not read is none.
	if got, err = s.SetStepRunResources(ctx, sr.ID, domain.StepResources{CPUSeconds: 3}); err != nil || got.Resources == nil || got.Resources.PeakMemoryBytes != 0 || got.Resources.CPUSeconds != 3 {
		t.Fatalf("partial resources = %+v, %v", got.Resources, err)
	}
	if got, err = s.SetStepRunResources(ctx, sr.ID, domain.StepResources{}); err != nil || got.Resources != nil {
		t.Fatalf("empty resources = %+v, %v", got.Resources, err)
	}

	listed, err := s.ListStepRuns(ctx, r.ID)
	if err != nil || len(listed) != 1 || listed[0].Role != "coder" || listed[0].Startup.FirstOutputAt == nil {
		t.Fatalf("listed = %+v, %v", listed, err)
	}
}
