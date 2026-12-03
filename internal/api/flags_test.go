package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// flagsDo sends a request with a bearer token and returns the status and body.
func flagsDo(t *testing.T, method, url, token, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

// D159: GET /api/projects/{project}/flags lists the project's flags with their
// state and the issue that named each; a viewer may read it.
func TestListFlags(t *testing.T) {
	st, srv, run, _ := testServer(t)
	ctx := t.Context()
	is, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	url := srv.URL + "/api/projects/gc/flags"

	var empty flagsJSON
	if code := getJSON(t, url, &empty); code != http.StatusOK || empty.Enabled || empty.Flags == nil || len(empty.Flags) != 0 {
		t.Fatalf("a project without flags = %d, %+v; want 200, flags off and an empty list", code, empty)
	}
	if err := st.SetProjectFlagsEnabled(ctx, is.ProjectID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertFlag(ctx, store.NewFlag{ProjectID: is.ProjectID, Key: "new-ui", IssueID: is.ID}); err != nil {
		t.Fatal(err)
	}

	var got flagsJSON
	if code := getJSON(t, url, &got); code != http.StatusOK || !got.Enabled || len(got.Flags) != 1 {
		t.Fatalf("GET flags = %d, %+v", code, got)
	}
	if f := got.Flags[0]; f.Key != "new-ui" || f.IssueKey != is.Key || f.IssueTitle != is.Title || f.State != string(domain.RolloutOff) || f.Percentage != 0 || f.AtFullSince != nil {
		t.Errorf("flag = %+v", f)
	}

	// D163: the flag shows its cleanup issue, the provider's reference first.
	f, err := st.GetFlag(ctx, is.ProjectID, "new-ui")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetFlagCleanupRef(ctx, f.ID, "https://github.com/acme/app/issues/9"); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Flags[0].CleanupIssueRef != "https://github.com/acme/app/issues/9" || got.Flags[0].CleanupIssueKey != "" {
		t.Errorf("a flag with an opened cleanup issue = %d, %+v", code, got.Flags[0])
	}
	synced := mustSyncedIssue(t, st, is.ProjectID)
	if _, err := st.SetFlagCleanupIssue(ctx, f.ID, synced.ID); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.Flags[0].CleanupIssueKey != synced.Key {
		t.Errorf("a flag with a synced cleanup issue = %d, %+v; want key %q", code, got.Flags[0], synced.Key)
	}

	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	if code, _ := flagsDo(t, http.MethodGet, url, viewerTok, ""); code != http.StatusOK {
		t.Errorf("viewer GET flags = %d, want 200", code)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, "", ""); code != http.StatusUnauthorized {
		t.Errorf("GET flags without a token = %d, want 401", code)
	}
	if code := getJSON(t, srv.URL+"/api/projects/nope/flags", nil); code != http.StatusNotFound {
		t.Errorf("GET flags of an unknown project = %d, want 404", code)
	}
}

// D154, D159: a member sets the cleanup days, a viewer cannot, a bad value is
// refused, and each change is recorded with the signed-in person.
func TestProjectSettings(t *testing.T) {
	st, srv, _, _ := testServer(t)
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	url := srv.URL + "/api/projects/gc/settings"

	var got projectSettingsJSON
	if code := getJSON(t, url, &got); code != http.StatusOK || got.FlagCleanupDays != 14 || got.FlagsEnabled || got.Changes == nil || len(got.Changes) != 0 {
		t.Fatalf("GET settings = %d, %+v; want the default 14 days and no changes", code, got)
	}
	if code, _ := flagsDo(t, http.MethodGet, url, viewerTok, ""); code != http.StatusOK {
		t.Errorf("viewer GET settings = %d, want 200", code)
	}

	if code, _ := flagsDo(t, http.MethodPut, url, viewerTok, `{"flagCleanupDays":30}`); code != http.StatusForbidden {
		t.Errorf("viewer PUT settings = %d, want 403", code)
	}
	for name, body := range map[string]string{
		"negative":     `{"flagCleanupDays":-1}`,
		"too large":    `{"flagCleanupDays":366}`,
		"missing":      `{}`,
		"not a number": `{"flagCleanupDays":"soon"}`,
	} {
		if code, _ := flagsDo(t, http.MethodPut, url, memberTok, body); code != http.StatusBadRequest {
			t.Errorf("PUT settings %s = %d, want 400", name, code)
		}
	}
	if code, _ := flagsDo(t, http.MethodPut, srv.URL+"/api/projects/nope/settings", memberTok, `{"flagCleanupDays":30}`); code != http.StatusNotFound {
		t.Errorf("PUT settings of an unknown project = %d, want 404", code)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.FlagCleanupDays != 14 || len(got.Changes) != 0 {
		t.Fatalf("settings after refused writes = %+v", got)
	}

	code, body := flagsDo(t, http.MethodPut, url, memberTok, `{"flagCleanupDays":30}`)
	if code != http.StatusOK {
		t.Fatalf("member PUT settings = %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &got); err != nil || got.FlagCleanupDays != 30 || len(got.Changes) != 1 {
		t.Fatalf("PUT reply = %+v, %v", got, err)
	}
	if c := got.Changes[0]; c.Setting != "flag_cleanup_days" || c.From != "14" || c.To != "30" || c.By != "member1" || c.At.IsZero() {
		t.Errorf("change = %+v, want 14 to 30 by the signed-in person", c)
	}

	// An administrator's change is theirs; the same value again changes nothing.
	if code, _ := flagsDo(t, http.MethodPut, url, testToken, `{"flagCleanupDays":0}`); code != http.StatusOK {
		t.Fatalf("admin PUT settings = %d", code)
	}
	if code, _ := flagsDo(t, http.MethodPut, url, testToken, `{"flagCleanupDays":0}`); code != http.StatusOK {
		t.Fatalf("repeated PUT settings = %d", code)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || got.FlagCleanupDays != 0 || len(got.Changes) != 2 {
		t.Fatalf("settings = %d, %+v; want 0 days and two changes", code, got)
	}
	if c := got.Changes[0]; c.From != "30" || c.To != "0" || c.By != testActorName {
		t.Errorf("newest change = %+v, want 30 to 0 by %s", c, testActorName)
	}
}

// rolloutStage is the progressive stage a flag was introduced at.
var rolloutStage = activities.ReleaseStage{Name: "rollout", Driver: "flagd", Progressive: true, Rollback: true, Steps: []config.RolloutStep{
	{Name: "internal"}, {Name: "test-pool", Gate: "none"}, {Name: "percentage", Percentage: 25}, {Name: "full"}}}

// fakeRollouts records the rollouts the API starts.
type fakeRollouts struct {
	started []activities.FlagRolloutInput
	err     error
}

func (f *fakeRollouts) StartFlagRollout(_ context.Context, in activities.FlagRolloutInput) error {
	f.started = append(f.started, in)
	return f.err
}

// rolloutFlag records a flag released by a merged issue at rolloutStage, in the
// state, and its release.
func rolloutFlag(t *testing.T, st *store.Store, run domain.Run, state domain.RolloutState, pct int) (domain.Flag, domain.Release) {
	t.Helper()
	ctx := t.Context()
	is, err := st.GetIssue(ctx, run.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	rel, _, err := st.CreateRelease(ctx, store.NewRelease{ProjectID: is.ProjectID, Repo: "misarescu/Goodreads-Clone", SHA: strings.Repeat("c", 40)})
	if err != nil {
		t.Fatal(err)
	}
	stage, err := json.Marshal(rolloutStage)
	if err != nil {
		t.Fatal(err)
	}
	f, err := st.UpsertFlag(ctx, store.NewFlag{ProjectID: is.ProjectID, Key: "new-ui", IssueID: is.ID, ReleaseID: &rel.ID, Stage: stage})
	if err != nil {
		t.Fatal(err)
	}
	if state != domain.RolloutOff {
		if f, err = st.SetFlagState(ctx, f.ID, state, pct); err != nil {
			t.Fatal(err)
		}
	}
	return f, rel
}

// D161: the flags list carries each flag's steps from its stage, the step it
// reaches next, whether a rollout runs, and the gate it waits at.
func TestListFlagsRollout(t *testing.T) {
	st, srv, run, _ := testServer(t)
	ctx := t.Context()
	f, _ := rolloutFlag(t, st, run, domain.RolloutTestPool, 0)
	url := srv.URL + "/api/projects/gc/flags"

	var got flagsJSON
	if code := getJSON(t, url, &got); code != http.StatusOK || len(got.Flags) != 1 {
		t.Fatalf("GET flags = %d, %+v", code, got)
	}
	g := got.Flags[0]
	wantSteps := []flagStepJSON{{Name: "internal", Approval: true}, {Name: "test-pool"}, {Name: "percentage", Percentage: 25, Approval: true}, {Name: "full", Approval: true}}
	if !slices.Equal(g.Steps, wantSteps) || g.NextStep != 2 || g.Rolling || g.Gate != nil {
		t.Fatalf("a flag at the test pool = steps %+v, next %d, rolling %v, gate %+v; want %+v, 2, idle", g.Steps, g.NextStep, g.Rolling, g.Gate, wantSteps)
	}

	frun, err := st.CreateRun(ctx, store.NewRun{FlagID: f.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "flag-rollout", TemporalWorkflowID: "flag/gc/new-ui", TemporalRunID: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	step, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: frun.ID, StepID: "percentage-25", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenApproval(ctx, store.NewApproval{StepRunID: step.ID, Reason: "Roll new-ui out to 25%", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK {
		t.Fatalf("GET flags = %d", code)
	}
	g = got.Flags[0]
	if !g.Rolling || g.Gate == nil || g.Gate.StepRunID != step.ID || g.Gate.RunID != frun.ID || g.Gate.Step != "percentage-25" {
		t.Errorf("a flag whose rollout waits at a gate = rolling %v, gate %+v", g.Rolling, g.Gate)
	}

	// A flag with no stage has no steps, and an empty list, not null.
	if _, err := st.UpsertFlag(ctx, store.NewFlag{ProjectID: f.ProjectID, Key: "old-flag", IssueID: f.IssueID}); err != nil {
		t.Fatal(err)
	}
	if code := getJSON(t, url, &got); code != http.StatusOK || len(got.Flags) != 2 {
		t.Fatalf("GET flags = %d, %+v", code, got)
	}
	for _, fl := range got.Flags {
		if fl.Key == "old-flag" && (fl.Steps == nil || len(fl.Steps) != 0 || fl.NextStep != 0) {
			t.Errorf("a flag without a stage = %+v", fl)
		}
	}
}

// D161: a decision on a flag's gate reaches the rollout's workflow: the
// inbox names the flag and the signal goes to the flag's run.
func TestFlagGateDecision(t *testing.T) {
	sig := &fakeSignaler{}
	st, srv, run, _ := testServerWith(t, sig)
	ctx := t.Context()
	f, _ := rolloutFlag(t, st, run, domain.RolloutOff, 0)
	frun, err := st.CreateRun(ctx, store.NewRun{FlagID: f.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "flag-rollout", TemporalWorkflowID: "flag/gc/new-ui", TemporalRunID: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	step, err := st.CreateStepRun(ctx, store.NewStepRun{RunID: frun.ID, StepID: "internal", Attempt: 1, Kind: domain.StepGate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenApproval(ctx, store.NewApproval{StepRunID: step.ID, Reason: "Roll `new-ui` out to internal users.", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	var inbox []approvalJSON
	if code := getJSON(t, srv.URL+"/api/approvals", &inbox); code != http.StatusOK || len(inbox) != 1 {
		t.Fatalf("inbox = %d, %+v", code, inbox)
	}
	if a := inbox[0]; a.IssueKey != "flag-new-ui" || a.Step != "internal" || a.FlagProject != "gc" || a.RunID != frun.ID || !strings.HasPrefix(a.IssueTitle, "Flag new-ui of ") {
		t.Errorf("inbox item = %+v", a)
	}
	if code := postDecision(t, srv.URL+"/api/gates/"+step.ID.String()+"/decision", "application/json", `{"decision":"approve"}`); code != http.StatusAccepted {
		t.Fatalf("decision = %d", code)
	}
	if len(sig.sent) != 1 || sig.sent[0].workflowID != "flag/gc/new-ui" || sig.sent[0].runID != "t1" || sig.sent[0].name != workflow.HumanDecisionSignal {
		t.Errorf("signals = %+v, want the decision to the flag's workflow execution", sig.sent)
	}
}

// D161: a member resumes a flag's rollout at the step after where it stands.
func TestResumeFlagRollout(t *testing.T) {
	rollouts := &fakeRollouts{}
	st, srv, run, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Rollouts = rollouts })
	ctx := t.Context()
	f, rel := rolloutFlag(t, st, run, domain.RolloutInternal, 0)
	if _, err := st.HoldFlag(ctx, f.ID, "step test-pool: rejected by mihai"); err != nil {
		t.Fatal(err)
	}
	_, viewerTok := createUserWithToken(t, st, "viewer1", "viewer password 1", domain.PresetViewer)
	_, memberTok := createUserWithToken(t, st, "member1", "member password 1", domain.PresetMember)
	url := srv.URL + "/api/projects/gc/flags/new-ui/rollout"

	if code, _ := flagsDo(t, http.MethodPost, url, viewerTok, ""); code != http.StatusForbidden {
		t.Errorf("viewer resume = %d, want 403", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, url, "", ""); code != http.StatusUnauthorized {
		t.Errorf("resume without a token = %d, want 401", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, srv.URL+"/api/projects/nope/flags/new-ui/rollout", memberTok, ""); code != http.StatusNotFound {
		t.Errorf("resume in an unknown project = %d, want 404", code)
	}
	if code, _ := flagsDo(t, http.MethodPost, srv.URL+"/api/projects/gc/flags/nope/rollout", memberTok, ""); code != http.StatusNotFound {
		t.Errorf("resume of an unknown flag = %d, want 404", code)
	}
	if len(rollouts.started) != 0 {
		t.Fatalf("refused resumes started %+v", rollouts.started)
	}

	code, body := flagsDo(t, http.MethodPost, url, memberTok, "")
	if code != http.StatusAccepted {
		t.Fatalf("member resume = %d: %s", code, body)
	}
	if len(rollouts.started) != 1 {
		t.Fatalf("started = %+v", rollouts.started)
	}
	in := rollouts.started[0]
	if in.FlagID != f.ID.String() || in.Project != "gc" || in.Key != "new-ui" || in.Repo != rel.Repo || in.From != 1 || in.By != "member1" ||
		in.Stage.Name != "rollout" || len(in.Stage.Steps) != 4 {
		t.Errorf("rollout = %+v, want the flag from step 1 (test-pool) by member1 with its stage", in)
	}

	// A rollout that runs refuses a second start, whichever way it is known.
	if _, err := st.CreateRun(ctx, store.NewRun{FlagID: f.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "flag-rollout", TemporalWorkflowID: "flag/gc/new-ui", TemporalRunID: "t1"}); err != nil {
		t.Fatal(err)
	}
	if code, _ := flagsDo(t, http.MethodPost, url, memberTok, ""); code != http.StatusConflict {
		t.Errorf("resume while a run is open = %d, want 409", code)
	}
	rollouts.err = activities.ErrRolloutRunning
	runs, _ := st.ListFlagRuns(ctx, f.ID)
	if _, err := st.TransitionRun(ctx, runs[0].ID, domain.ExecPending, domain.ExecFailed); err != nil {
		t.Fatal(err)
	}
	if code, _ := flagsDo(t, http.MethodPost, url, memberTok, ""); code != http.StatusConflict {
		t.Errorf("resume while the workflow is running = %d, want 409", code)
	}
	rollouts.err = errors.New("temporal is down")
	if code, _ := flagsDo(t, http.MethodPost, url, memberTok, ""); code != http.StatusBadGateway {
		t.Errorf("resume with the workflow unreachable = %d, want 502", code)
	}

	// At full there is nothing to resume.
	if _, err := st.SetFlagState(ctx, f.ID, domain.RolloutFull, 0); err != nil {
		t.Fatal(err)
	}
	rollouts.err = nil
	n := len(rollouts.started)
	if code, _ := flagsDo(t, http.MethodPost, url, memberTok, ""); code != http.StatusConflict || len(rollouts.started) != n {
		t.Errorf("resume of a flag at full = %d, want 409 and no start", code)
	}
}

// D161: a flag off with no rollout running starts from the first step; one
// without a stage or without Temporal cannot be resumed.
func TestResumeFlagRolloutEdges(t *testing.T) {
	st, srv, run, _ := testServer(t)
	_, _ = rolloutFlag(t, st, run, domain.RolloutOff, 0)
	url := srv.URL + "/api/projects/gc/flags/new-ui/rollout"
	if code, _ := flagsDo(t, http.MethodPost, url, testToken, ""); code != http.StatusServiceUnavailable {
		t.Errorf("resume without Temporal = %d, want 503", code)
	}

	rollouts := &fakeRollouts{}
	st2, srv2, run2, _ := testServerFull(t, nil, AuthConfig{}, func(s *Server) { s.Rollouts = rollouts })
	rolloutFlag(t, st2, run2, domain.RolloutOff, 0)
	if code, _ := flagsDo(t, http.MethodPost, srv2.URL+"/api/projects/gc/flags/new-ui/rollout", testToken, ""); code != http.StatusAccepted || len(rollouts.started) != 1 || rollouts.started[0].From != 0 {
		t.Errorf("start of an off flag = %d, %+v; want 202 from step 0", code, rollouts.started)
	}

	is, err := st2.GetIssue(t.Context(), run2.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.UpsertFlag(t.Context(), store.NewFlag{ProjectID: is.ProjectID, Key: "bare", IssueID: is.ID}); err != nil {
		t.Fatal(err)
	}
	if code, _ := flagsDo(t, http.MethodPost, srv2.URL+"/api/projects/gc/flags/bare/rollout", testToken, ""); code != http.StatusConflict {
		t.Errorf("resume of a flag without a stage = %d, want 409", code)
	}
}

// mustSyncedIssue creates the issue intake would sync from a cleanup issue.
func mustSyncedIssue(t *testing.T, st *store.Store, projectID uuid.UUID) domain.Issue {
	t.Helper()
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: projectID, Type: domain.IssueTask, Title: "Remove flag new-ui",
		Status: domain.IssueDraft, CreatedBy: "test", Labels: []string{domain.LabelFlagCleanup}})
	if err != nil {
		t.Fatal(err)
	}
	return is
}
