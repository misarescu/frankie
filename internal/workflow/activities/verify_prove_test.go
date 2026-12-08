package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// fakeCreator is a VerifyStarter that can make a run without starting it.
type fakeCreator struct {
	made []VerifyStart
	err  error
	id   uuid.UUID
}

func (f *fakeCreator) Start(context.Context, VerifyStart) (uuid.UUID, error) {
	return uuid.Nil, errors.New("verify.prove makes the run, it does not start it")
}

func (f *fakeCreator) Create(_ context.Context, in VerifyStart) (VerifyRunInput, error) {
	f.made = append(f.made, in)
	if f.err != nil {
		return VerifyRunInput{}, f.err
	}
	return VerifyRunInput{VerifyRunID: f.id.String(), ProjectID: in.ProjectID.String(), Target: "staging", Trigger: in.Trigger, Ref: in.Ref,
		MaxJourneys: in.MaxJourneys, BudgetCapUSD: in.BudgetCapUSD}, nil
}

// M20, D251: the proof run is a run of the project, on the issue's branch,
// walking one journey on a small budget, named for the step that asked.
func TestStartVerifyProof_M20(t *testing.T) {
	f := newVerifyFx(t, nil)
	is, err := f.st.CreateIssue(t.Context(), store.NewIssue{ProjectID: f.projectID, Type: domain.IssueTask, Title: "Write the Verify feature map", Status: domain.IssueReady, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	c := &fakeCreator{id: uuid.New()}
	f.a.VerifyStarter = c
	in := IssueRunInput{IssueID: is.ID.String(), IssueKey: is.Key}
	run := func() (VerifyRunInput, error) {
		v, err := activityEnv(f.a).ExecuteActivity(f.a.StartVerifyProof, in, "agent/gc-1/map")
		if err != nil {
			return VerifyRunInput{}, err
		}
		var out VerifyRunInput
		return out, v.Get(&out)
	}
	got, err := run()
	if err != nil {
		t.Fatal(err)
	}
	want := VerifyStart{ProjectID: f.projectID, Trigger: domain.VerifyTriggerProve, Ref: "agent/gc-1/map", MaxJourneys: 1, BudgetCapUSD: 1, By: "verify.prove of " + is.Key}
	if len(c.made) != 1 || !reflect.DeepEqual(c.made[0], want) {
		t.Errorf("asked for %+v, want %+v", c.made, want)
	}
	if got.VerifyRunID != c.id.String() || got.MaxJourneys != 1 {
		t.Errorf("input = %+v", got)
	}

	// A target that is busy, or none to prove against, fails for good with what to fix.
	for name, why := range map[string]error{"busy": ErrVerifyTargetBusy, "no target": ErrVerifyTargetUnknown, "bad config": ErrVerifyConfig} {
		c.err = fmt.Errorf("%w: detail", why)
		if _, err := run(); err == nil || !nonRetryable(err) {
			t.Errorf("%s: err = %v, want a refusal a retry cannot fix", name, err)
		}
	}
	c.err = errors.New("the database is away")
	if _, err := run(); err == nil || nonRetryable(err) {
		t.Errorf("a store error = %v, want a retryable one", err)
	}
	// A starter that cannot make a run without starting it is refused.
	f.a.VerifyStarter = nil
	if _, err := run(); err == nil || !nonRetryable(err) {
		t.Errorf("no starter = %v, want a refusal", err)
	}
}

func finishedProof(t *testing.T, f *verifyFx, status domain.VerifyRunStatus, report string) string {
	t.Helper()
	r := f.newRun(t, "staging")
	if _, err := f.st.StartVerifyRun(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	fin := store.FinishVerifyRun{ID: r.ID, Status: status, Summary: "the run's summary"}
	if report != "" {
		fin.Report = json.RawMessage(report)
	}
	if _, err := f.st.FinishVerifyRun(t.Context(), fin); err != nil {
		t.Fatal(err)
	}
	return r.ID.String()
}

func judge(t *testing.T, f *verifyFx, id string) VerifyProof {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.JudgeVerifyProof, id)
	if err != nil {
		t.Fatal(err)
	}
	var out VerifyProof
	if err := v.Get(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// M20, D251: the proof passes with a journey that passed; otherwise it says what
// the verifier saw so the map's writer can fix it, and a run that ended in error
// says it is not a verdict on the map.
func TestJudgeVerifyProof_M20(t *testing.T) {
	f := newVerifyFx(t, nil)
	passed := `{"journeys":[{"feature":"sign-in","journey":"sign in","status":"passed"},{"feature":"search","journey":"find","status":"failed","notes":"no search box"}],"findings":[],"uncovered":[],"summary":"ok"}`
	if p := judge(t, f, finishedProof(t, f, domain.VerifyFailed, passed)); !p.Passed || p.Error {
		t.Errorf("one journey passed: %+v", p)
	}

	failed := `{"journeys":[{"feature":"sign-in","journey":"sign in","status":"failed","notes":"the map says Log in, the page says Sign in"}],"findings":[],"uncovered":[{"feature":"search","reason":"needs a credential"}],"summary":"could not follow the map"}`
	p := judge(t, f, finishedProof(t, f, domain.VerifyFailed, failed))
	if p.Passed || p.Error {
		t.Fatalf("no journey passed: %+v", p)
	}
	for _, want := range []string{"could not follow the map", "sign-in / sign in: failed: the map says Log in, the page says Sign in", "not covered: search: needs a credential", "Fix the map"} {
		if !strings.Contains(p.Feedback, want) {
			t.Errorf("feedback lacks %q:\n%s", want, p.Feedback)
		}
	}

	if p := judge(t, f, finishedProof(t, f, domain.VerifyInconclusive, "")); p.Passed || p.Error || p.Feedback == "" {
		t.Errorf("a run with no report: %+v", p)
	}
	if p := judge(t, f, finishedProof(t, f, domain.VerifyError, "")); p.Passed || !p.Error || !strings.Contains(p.Summary, "the run's summary") {
		t.Errorf("a run in error: %+v", p)
	}
	r := f.newRun(t, "staging")
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.JudgeVerifyProof, r.ID.String()); err == nil {
		t.Error("a run that is not over was judged")
	}
}

// M20, D251: a proof run files no findings: what a draft map lacks is not a bug
// of the application, and the report's journeys alone decide the step.
func TestFileVerifyFindingsSkipsProofRuns_M20(t *testing.T) {
	f := newFilingFx(t)
	id := uuid.New()
	pr, err := f.st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ID: id, ProjectID: f.projectID, Target: "staging", Trigger: domain.VerifyTriggerProve, BudgetUSD: 1,
		TemporalWorkflowID: VerifyRunWorkflowID(id), RequestedBy: "verify.prove"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.StartVerifyRun(t.Context(), pr.ID); err != nil {
		t.Fatal(err)
	}
	f.vr = pr
	out, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("cover-overlaps", "Cover overlaps"))})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.tr.created) != 0 || len(f.tr.commented) != 0 || len(f.recorded(t)) != 0 {
		t.Errorf("a proof run filed %d issues, %d comments", len(f.tr.created), len(f.tr.commented))
	}
	if out.Status != domain.VerifyFailed || len(out.Report) == 0 {
		t.Errorf("outcome = %+v, want the report kept and the status the report's", out)
	}
}

// The proof run's limits reach the session: the task says it is a proof of a
// draft map and how many journeys to walk.
func TestVerifyTaskProofRun_M20(t *testing.T) {
	d := verifyTaskData{RunID: uuid.New(), Target: "staging", URL: "https://stage.example.com", Repo: "acme/web", SHA: testBaseSHA,
		Trigger: domain.VerifyTriggerProve, BudgetUSD: 1, MaxJourneys: 1}
	task := verifyTask(d)
	for _, want := range []string{"This is a proof run", "at most 1 journey", "mark the journey `failed`", "leave `findings` empty"} {
		if !strings.Contains(task, want) {
			t.Errorf("task lacks %q:\n%s", want, task)
		}
	}
	d.Trigger = domain.VerifyTriggerOnDemand
	if strings.Contains(verifyTask(d), "proof run") {
		t.Error("an ordinary run was told it is a proof run")
	}
}

// The proof run's budget is the lesser of the target's and the cap.
func TestPrepareVerifySessionBudgetCap_M20(t *testing.T) {
	f := newVerifyFx(t, nil)
	r := f.newRun(t, "staging") // the target's budget is 2
	in := f.input(r)
	in.BudgetCapUSD, in.MaxJourneys = 1, 1
	s, err := f.prepare(in, f.a)
	if err != nil {
		t.Fatal(err)
	}
	if s.Run.Step.BudgetUSD != 1 {
		t.Errorf("budget = %v, want the cap of 1 below the target's 2", s.Run.Step.BudgetUSD)
	}
}
