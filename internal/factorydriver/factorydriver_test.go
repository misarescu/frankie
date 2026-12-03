package factorydriver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// rolloutStage is the stage a flag was introduced at, as its row keeps it.
const rolloutStage = `{"Name":"rollout","Progressive":true,"Steps":[{"name":"internal"},{"name":"test-pool"},{"name":"percentage","percentage":25},{"name":"full"}]}`

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// world is two projects, each with a release deployed to staging and a flag
// named new-ui rolling out, so that a call that read the wrong project would
// show.
type world struct {
	st *store.Store
	a  project
	b  project
	d  *Driver
}

type project struct {
	domain.Project
	issue   domain.Issue
	release domain.Release
	flag    domain.Flag
	run     domain.Run
}

func newWorld(t *testing.T) *world {
	t.Helper()
	st := storetest.New(t)
	w := &world{st: st, d: &Driver{Store: st, Now: func() time.Time { return now }}}
	w.a = w.project(t, "acme/app", "ac", "a")
	w.b = w.project(t, "beta/app", "be", "b")
	return w
}

func (w *world) project(t *testing.T, repo, prefix, mark string) project {
	t.Helper()
	ctx := t.Context()
	p, err := w.st.CreateProject(ctx, repo, prefix)
	if err != nil {
		t.Fatal(err)
	}
	is, err := w.st.CreateIssue(ctx, store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "New UI " + mark, Status: domain.IssueMerged,
		SourceRef: "https://github.com/" + repo + "/issues/1", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	rel, _, err := w.st.CreateRelease(ctx, store.NewRelease{ProjectID: p.ID, Repo: repo, SHA: strings.Repeat(mark, 40)})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := w.st.CreateDeployment(ctx, store.NewDeployment{ReleaseID: rel.ID, Stage: "staging", Driver: "flux"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.TransitionDeployment(ctx, dep.ID, domain.ReleasePending, domain.ReleaseInProgress, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.TransitionDeployment(ctx, dep.ID, domain.ReleaseInProgress, domain.ReleaseSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.SetDeploymentVerification(ctx, dep.ID, domain.Verification{Passed: true, Summary: "12 tests passed in " + mark}); err != nil {
		t.Fatal(err)
	}
	flag, err := w.st.UpsertFlag(ctx, store.NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID, ReleaseID: &rel.ID, Stage: json.RawMessage(rolloutStage)})
	if err != nil {
		t.Fatal(err)
	}
	run, err := w.st.CreateRun(ctx, store.NewRun{FlagID: flag.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "flag-rollout", TemporalWorkflowID: "flag-" + prefix})
	if err != nil {
		t.Fatal(err)
	}
	rel, err = w.st.GetRelease(ctx, rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	return project{Project: p, issue: is, release: rel, flag: flag, run: run}
}

// gate opens a human gate of the project's flag at a rollout step.
func (w *world) gate(t *testing.T, p project, step string) uuid.UUID {
	t.Helper()
	sr, err := w.st.CreateStepRun(t.Context(), store.NewStepRun{RunID: p.run.ID, StepID: step, Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.OpenApproval(t.Context(), store.NewApproval{StepRunID: sr.ID, Reason: "Roll flag `new-ui` out to " + step, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return sr.ID
}

func (p project) scope() Scope {
	return Scope{ProjectID: p.ID, ReleaseID: &p.release.ID, By: "agent:release-agent"}
}

func call(t *testing.T, d *Driver, scope Scope, tool string, args string) (map[string]any, error) {
	t.Helper()
	out, err := d.Call(context.Background(), scope, tool, json.RawMessage(args))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("%s returned %q: %v", tool, out, err)
	}
	return m, nil
}

// M17, D211: release_status is the session's release: its stages with their
// phase and verification. A session of another project cannot read it.
func TestReleaseStatus(t *testing.T) {
	w := newWorld(t)
	got, err := call(t, w.d, w.a.scope(), "release_status", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if got["id"] != w.a.release.ID.String() || got["status"] != "pending" {
		t.Errorf("release = %v", got)
	}
	stages, _ := got["stages"].([]any)
	if len(stages) != 1 {
		t.Fatalf("stages = %v", got["stages"])
	}
	st := stages[0].(map[string]any)
	ver, _ := st["verification"].(map[string]any)
	if st["stage"] != "staging" || st["phase"] != "succeeded" || ver["summary"] != "12 tests passed in a" {
		t.Errorf("stage = %v", st)
	}

	// The release of project B, asked for from a session of project A.
	cross := Scope{ProjectID: w.a.ID, ReleaseID: &w.b.release.ID, By: "agent:release-agent"}
	if _, err := call(t, w.d, cross, "release_status", `{}`); err == nil || !strings.Contains(err.Error(), "not found in this project") {
		t.Errorf("another project's release was read: %v", err)
	}
	if _, err := call(t, w.d, Scope{ProjectID: w.a.ID}, "release_status", `{}`); err == nil || !strings.Contains(err.Error(), "belongs to no release") {
		t.Errorf("a session without a release: %v", err)
	}
	if _, err := call(t, w.d, Scope{}, "release_status", `{}`); err == nil {
		t.Error("a session without a project reads")
	}
}

func TestStageStatus(t *testing.T) {
	w := newWorld(t)
	got, err := call(t, w.d, w.a.scope(), "stage_status", `{"stage":"staging"}`)
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := got["deployment"].(map[string]any)
	ver, _ := dep["verification"].(map[string]any)
	if got["deployed"] != true || got["release"] != w.a.release.ID.String() || dep["phase"] != "succeeded" || ver["passed"] != true {
		t.Errorf("stage = %v", got)
	}

	// A stage the release has not reached is an answer, not an error.
	got, err = call(t, w.d, w.a.scope(), "stage_status", `{"stage":"production"}`)
	if err != nil || got["deployed"] != false || !strings.Contains(fmt.Sprint(got["message"]), "not reached") {
		t.Errorf("an unreached stage = %v, %v", got, err)
	}

	// Without a release, the project's latest release that reached the stage:
	// project B's release is never the answer for project A.
	got, err = call(t, w.d, Scope{ProjectID: w.a.ID}, "stage_status", `{"stage":"staging"}`)
	dep, _ = got["deployment"].(map[string]any)
	ver, _ = dep["verification"].(map[string]any)
	if err != nil || got["release"] != w.a.release.ID.String() || ver["summary"] != "12 tests passed in a" {
		t.Errorf("project's stage = %v, %v", got, err)
	}
	got, err = call(t, w.d, Scope{ProjectID: w.a.ID}, "stage_status", `{"stage":"production"}`)
	if err != nil || got["deployed"] != false {
		t.Errorf("project without the stage = %v, %v", got, err)
	}
	if _, err := call(t, w.d, w.a.scope(), "stage_status", `{"stage":" "}`); err == nil {
		t.Error("an empty stage was read")
	}
}

// M17, D211: the rollout's steps, where it stands, the gate that waits with the
// advice on it, and what happened at earlier steps.
func TestFlagRolloutStatus(t *testing.T) {
	w := newWorld(t)
	internal := w.gate(t, w.a, "internal")
	if _, err := w.st.DecideApproval(t.Context(), internal, domain.ApprovalApproved, "ana", "go ahead"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.SetFlagState(t.Context(), w.a.flag.ID, domain.RolloutInternal, 0); err != nil {
		t.Fatal(err)
	}
	testPool := w.gate(t, w.a, "test-pool")
	if _, err := w.st.SetApprovalAdvice(t.Context(), testPool, domain.Advice{By: "agent:release-agent", Decision: domain.AdviceHold, Reason: "wait", At: now}); err != nil {
		t.Fatal(err)
	}

	got, err := call(t, w.d, w.a.scope(), "flag_rollout_status", `{"flag":"new-ui"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got["state"] != "internal" || got["current_step"] != "test-pool" {
		t.Errorf("status = %v", got)
	}
	var steps []string
	for _, s := range got["steps"].([]any) {
		m := s.(map[string]any)
		steps = append(steps, fmt.Sprintf("%s:%s", m["step"], m["state"]))
	}
	if want := "internal:done test-pool:waiting percentage-25:next full:next"; strings.Join(steps, " ") != want {
		t.Errorf("steps = %v, want %s", steps, want)
	}
	gate, _ := got["pending_gate"].(map[string]any)
	advice, _ := gate["advice"].(map[string]any)
	if gate["step"] != "test-pool" || advice["decision"] != "hold" {
		t.Errorf("pending gate = %v", gate)
	}
	history, _ := got["history"].([]any)
	if len(history) != 2 {
		t.Fatalf("history = %v", history)
	}
	first := history[0].(map[string]any)
	if first["step"] != "internal" || first["decision"] != "approved" || first["decided_by"] != "ana" || first["comment"] != "go ahead" {
		t.Errorf("history[0] = %v", first)
	}

	// Project B has a flag of the same key, which A's sessions never see; a flag
	// only B has is not A's.
	if _, err := w.st.UpsertFlag(t.Context(), store.NewFlag{ProjectID: w.b.ID, Key: "beta-only", IssueID: w.b.issue.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, w.d, w.a.scope(), "flag_rollout_status", `{"flag":"beta-only"}`); err == nil || !strings.Contains(err.Error(), "no flag") {
		t.Errorf("another project's flag was read: %v", err)
	}
	got, err = call(t, w.d, w.b.scope(), "flag_rollout_status", `{"flag":"new-ui"}`)
	if err != nil || got["state"] != "off" || got["pending_gate"] != nil {
		t.Errorf("project B's flag = %v, %v", got, err)
	}
}

// M17, D211: the proposal lands as advice on the pending gate of that flag's
// step in this project, replaces an earlier one, and never decides the gate.
func TestProposeRolloutStep(t *testing.T) {
	w := newWorld(t)
	gateA := w.gate(t, w.a, "internal")
	gateB := w.gate(t, w.b, "internal")
	args := func(flag, step, decision, reason string) string {
		b, _ := json.Marshal(map[string]string{"flag": flag, "step": step, "decision": decision, "reason": reason})
		return string(b)
	}

	got, err := call(t, w.d, w.a.scope(), "propose_rollout_step", args("new-ui", "internal", "advance", "  Staging passed with the flag off and on.  "))
	if err != nil || got["recorded"] != true || got["decision"] != "advance" {
		t.Fatalf("propose = %v, %v", got, err)
	}
	ap, err := w.st.GetApproval(t.Context(), gateA)
	if err != nil || ap.Status != domain.ApprovalPending || ap.Advice == nil {
		t.Fatalf("gate A = %+v, %v", ap, err)
	}
	if a := *ap.Advice; a.By != "agent:release-agent" || a.Decision != "advance" || a.Reason != "Staging passed with the flag off and on." || !a.At.Equal(now) {
		t.Errorf("advice = %+v", a)
	}
	if other, _ := w.st.GetApproval(t.Context(), gateB); other.Advice != nil {
		t.Errorf("project B's gate of the same flag key got A's advice: %+v", other.Advice)
	}

	// A later proposal replaces it.
	if _, err := call(t, w.d, w.a.scope(), "propose_rollout_step", args("new-ui", "internal", "hold", "The suite is red.")); err != nil {
		t.Fatal(err)
	}
	if ap, _ := w.st.GetApproval(t.Context(), gateA); ap.Advice == nil || ap.Advice.Decision != "hold" || ap.Advice.Reason != "The suite is red." {
		t.Errorf("advice after the second proposal = %+v", ap.Advice)
	}

	// No gate waits for the step, or for the flag, or the flag is unknown.
	_, err = call(t, w.d, w.a.scope(), "propose_rollout_step", args("new-ui", "full", "advance", "r"))
	if err == nil || !strings.Contains(err.Error(), "no gate waits at step \"full\"") || !strings.Contains(err.Error(), "waits at internal") {
		t.Errorf("a step with no gate: %v", err)
	}
	if _, err := call(t, w.d, w.a.scope(), "propose_rollout_step", args("nope", "internal", "advance", "r")); err == nil || !strings.Contains(err.Error(), "no flag") {
		t.Errorf("an unknown flag: %v", err)
	}
	for _, bad := range []string{args("new-ui", "internal", "approve", "r"), args("new-ui", "internal", "advance", " "), args("new-ui", " ", "advance", "r")} {
		if _, err := call(t, w.d, w.a.scope(), "propose_rollout_step", bad); err == nil {
			t.Errorf("%s was recorded", bad)
		}
	}

	// Once a person decided the gate there is nothing to propose for.
	if _, err := w.st.DecideApproval(t.Context(), gateA, domain.ApprovalApproved, "ana", ""); err != nil {
		t.Fatal(err)
	}
	_, err = call(t, w.d, w.a.scope(), "propose_rollout_step", args("new-ui", "internal", "hold", "late"))
	if err == nil || !strings.Contains(err.Error(), "no gate of flag \"new-ui\" waits") {
		t.Errorf("a decided gate: %v", err)
	}
	if ap, _ := w.st.GetApproval(t.Context(), gateA); ap.Status != domain.ApprovalApproved || ap.Advice.Decision != "hold" {
		t.Errorf("the decided gate = %+v", ap)
	}
}

func TestUnknownTool(t *testing.T) {
	w := newWorld(t)
	if _, err := call(t, w.d, w.a.scope(), "deploy", `{}`); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("err = %v", err)
	}
	if _, err := call(t, w.d, w.a.scope(), "stage_status", `[1]`); err == nil {
		t.Error("arguments that are not an object were accepted")
	}
}
