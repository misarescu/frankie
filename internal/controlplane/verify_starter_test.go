package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// configFiles is a repository's files by "<ref>:<path>"; a bare path is served
// at any ref.
type configFiles map[string]string

func (configFiles) ResolveRef(context.Context, string, string) (string, error) { return "sha", nil }

func (f configFiles) FileAt(_ context.Context, _, path, ref string) ([]byte, bool, error) {
	if v, ok := f[ref+":"+path]; ok {
		return []byte(v), true, nil
	}
	if v, ok := f[path]; ok {
		return []byte(v), true, nil
	}
	return nil, false, nil
}

// recordedStart is a workflow the fake client was asked to start.
type recordedStart struct {
	opts  client.StartWorkflowOptions
	input activities.VerifyRunInput
}

type fakeExecutor struct {
	started []recordedStart
	err     error
}

func (f *fakeExecutor) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, _ any, args ...any) (client.WorkflowRun, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.started = append(f.started, recordedStart{opts: opts, input: args[0].(activities.VerifyRunInput)})
	return nil, nil
}

const starterConfig = `verify:
  targets:
    - name: staging
      url: https://stage.example.com
      budgetUSD: 2
    - name: prod
      url: https://example.com
      onDemand: false
      schedule: "0 6 * * *"
`

type starterFx struct {
	st      *store.Store
	project uuid.UUID
	files   configFiles
	exec    *fakeExecutor
	starter *VerifyStarter
}

func newStarterFx(t *testing.T) *starterFx {
	t.Helper()
	st := storetest.New(t)
	box, err := secrets.NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cred, err := box.Encrypt([]byte("token"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GH", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		BaseURL: "https://github.com", APIURL: "https://api.github.com", EncryptedCredential: cred})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: "misarescu/Goodreads-Clone", BaseBranch: "main", ProjectKeyPrefix: "gc"})
	if err != nil {
		t.Fatal(err)
	}
	f := &starterFx{st: st, project: repo.Projects[0].ID, files: configFiles{config.ProjectConfigPath: starterConfig}, exec: &fakeExecutor{}}
	f.starter = &VerifyStarter{Store: st, Files: f.files, Client: f.exec}
	return f
}

// M20, D249: starting a Verify run records it, queued, with the budget its
// target sets and who asked, and starts the VerifyRun workflow named for it,
// once, with what it needs to resolve the rest.
func TestVerifyStarterStarts_M20(t *testing.T) {
	f := newStarterFx(t)
	release, _, err := f.st.CreateRelease(t.Context(), store.NewRelease{ProjectID: f.project, Repo: "misarescu/Goodreads-Clone", SHA: "aaaaaaa1"})
	if err != nil {
		t.Fatal(err)
	}
	rel := release.ID
	id, err := f.starter.Start(t.Context(), VerifyStart{ProjectID: f.project, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, By: "mihai"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.st.GetVerifyRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != domain.VerifyQueued || run.Target != "staging" || run.Trigger != domain.VerifyTriggerOnDemand || run.BudgetUSD != 2 || run.RequestedBy != "mihai" ||
		run.TemporalWorkflowID != "verify/"+id.String() || run.ReleaseID != uuid.Nil {
		t.Errorf("run = %+v", run)
	}
	if len(f.exec.started) != 1 {
		t.Fatalf("started %d workflows", len(f.exec.started))
	}
	got := f.exec.started[0]
	if got.opts.ID != "verify/"+id.String() || got.opts.TaskQueue != workflow.TaskQueue || got.opts.WorkflowIDReusePolicy != enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE {
		t.Errorf("options = %+v", got.opts)
	}
	want := activities.VerifyRunInput{VerifyRunID: id.String(), ProjectID: f.project.String(), Target: "staging", Trigger: domain.VerifyTriggerOnDemand}
	if !reflect.DeepEqual(got.input, want) {
		t.Errorf("input = %+v, want %+v", got.input, want)
	}

	// The release, the ref and the default budget of a run another trigger asks for.
	f.files["feat/map:"+config.ProjectConfigPath] = starterConfig
	changes := []activities.VerifyChangeInput{{Key: "gc-1", Title: "Add search", Type: domain.IssueTask, Labels: []string{"needs-spec-approval"},
		Flag: "new-ui", Spec: "Search shows the author.", AcceptanceCriteria: []string{"The author is on the result."}}}
	id2, err := f.starter.Start(t.Context(), VerifyStart{ProjectID: f.project, Target: "prod", Trigger: domain.VerifyTriggerRelease, ReleaseID: rel, Ref: "feat/map", By: "release", Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	run2, _ := f.st.GetVerifyRun(t.Context(), id2)
	if run2.BudgetUSD != config.DefaultVerifyBudgetUSD || run2.ReleaseID != rel {
		t.Errorf("run = %+v", run2)
	}
	if in := f.exec.started[1].input; in.ReleaseID != rel.String() || in.Ref != "feat/map" || in.Trigger != domain.VerifyTriggerRelease {
		t.Errorf("input = %+v", in)
	}
	if !reflect.DeepEqual(f.exec.started[1].input.Changes, changes) {
		t.Errorf("changes = %+v, want %+v", f.exec.started[1].input.Changes, changes)
	}
}

// A target that is not there, one that a person may not start, a run already
// active and a configuration that does not parse each refuse with their own
// error, and start and record nothing; a target that waits for the schedule can
// be started by it.
func TestVerifyStarterRefusals_M20(t *testing.T) {
	f := newStarterFx(t)
	start := func(target string, trigger domain.VerifyTrigger) error {
		_, err := f.starter.Start(t.Context(), VerifyStart{ProjectID: f.project, Target: target, Trigger: trigger, By: "t"})
		return err
	}
	if err := start("qa", domain.VerifyTriggerOnDemand); !errors.Is(err, activities.ErrVerifyTargetUnknown) {
		t.Errorf("an unknown target: %v", err)
	}
	if err := start("prod", domain.VerifyTriggerOnDemand); !errors.Is(err, activities.ErrVerifyNotOnDemand) {
		t.Errorf("a target with onDemand: false: %v", err)
	}
	if len(f.exec.started) != 0 {
		t.Fatalf("started %d workflows for refused requests", len(f.exec.started))
	}
	if runs, _ := f.st.ListVerifyRuns(t.Context(), f.project, "", 10); len(runs) != 0 {
		t.Errorf("recorded %d runs for refused requests", len(runs))
	}

	if err := start("prod", domain.VerifyTriggerSchedule); err != nil {
		t.Errorf("the schedule starts a target that is not on demand: %v", err)
	}
	if err := start("staging", domain.VerifyTriggerOnDemand); err != nil {
		t.Fatal(err)
	}
	err := start("staging", domain.VerifyTriggerOnDemand)
	if !errors.Is(err, activities.ErrVerifyTargetBusy) {
		t.Errorf("a second run of a busy target: %v", err)
	}
	if err := start("prod", domain.VerifyTriggerOnDemand); errors.Is(err, activities.ErrVerifyTargetBusy) {
		t.Error("a run of one target keeps another from starting")
	}

	f.files[config.ProjectConfigPath] = "verify: [oops\n"
	if err := start("staging", domain.VerifyTriggerSchedule); !errors.Is(err, activities.ErrVerifyConfig) {
		t.Errorf("a config that does not parse: %v", err)
	}
	delete(f.files, config.ProjectConfigPath)
	if err := start("staging", domain.VerifyTriggerSchedule); !errors.Is(err, activities.ErrVerifyTargetUnknown) {
		t.Errorf("a repository without a config: %v", err)
	}
	if _, err := f.starter.Start(t.Context(), VerifyStart{ProjectID: uuid.New(), Target: "staging", Trigger: domain.VerifyTriggerOnDemand}); !errors.Is(err, activities.ErrVerifyConfig) {
		t.Errorf("a project without a repository: %v", err)
	}
}

// A workflow that cannot be started ends its run in error at once, so the run
// does not wait for good and the target is not kept busy.
func TestVerifyStarterWorkflowFailure_M20(t *testing.T) {
	f := newStarterFx(t)
	f.exec.err = fmt.Errorf("temporal unavailable")
	_, err := f.starter.Start(t.Context(), VerifyStart{ProjectID: f.project, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, By: "t"})
	if err == nil {
		t.Fatal("start succeeded")
	}
	runs, lerr := f.st.ListVerifyRuns(t.Context(), f.project, "staging", 10)
	if lerr != nil || len(runs) != 1 || runs[0].Status != domain.VerifyError || runs[0].Summary == "" {
		t.Fatalf("runs = %+v, %v", runs, lerr)
	}
	f.exec.err = nil
	if _, err := f.starter.Start(t.Context(), VerifyStart{ProjectID: f.project, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, By: "t"}); err != nil {
		t.Errorf("the target is busy after a failed start: %v", err)
	}
}

// M20, D251: a proof run of a draft map asks for no target: Create picks the
// first one that allows runs on demand, on the branch's own config, with the
// journey limit and the budget cap in the input, and starts nothing (the
// workflow runs it as a child).
func TestVerifyStarterCreatesProofRun_M20(t *testing.T) {
	f := newStarterFx(t)
	f.files["agent/gc-1/map:"+config.ProjectConfigPath] = starterConfig
	in, err := f.starter.Create(t.Context(), VerifyStart{ProjectID: f.project, Trigger: domain.VerifyTriggerProve, Ref: "agent/gc-1/map",
		MaxJourneys: 1, BudgetCapUSD: 1, By: "verify.prove"})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(in.VerifyRunID)
	want := activities.VerifyRunInput{VerifyRunID: id.String(), ProjectID: f.project.String(), Target: "staging", Trigger: domain.VerifyTriggerProve,
		Ref: "agent/gc-1/map", MaxJourneys: 1, BudgetCapUSD: 1}
	if !reflect.DeepEqual(in, want) {
		t.Errorf("input = %+v, want %+v", in, want)
	}
	run, err := f.st.GetVerifyRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Trigger != domain.VerifyTriggerProve || run.BudgetUSD != 1 || run.Status != domain.VerifyQueued {
		t.Errorf("run = %+v, want queued, prove, budget capped at 1 (the target's is 2)", run)
	}
	if len(f.exec.started) != 0 {
		t.Errorf("Create started %d workflows", len(f.exec.started))
	}
	// The run is active, so a second proof of the target is refused.
	if _, err := f.starter.Create(t.Context(), VerifyStart{ProjectID: f.project, Trigger: domain.VerifyTriggerProve, Ref: "agent/gc-1/map"}); !errors.Is(err, activities.ErrVerifyTargetBusy) {
		t.Errorf("second proof = %v, want busy", err)
	}
}

// A project whose targets all refuse runs on demand has none to prove against.
func TestVerifyStarterProofNeedsOnDemandTarget_M20(t *testing.T) {
	f := newStarterFx(t)
	f.files[config.ProjectConfigPath] = "verify:\n  targets:\n    - name: prod\n      url: https://example.com\n      onDemand: false\n      schedule: \"0 6 * * *\"\n"
	if _, err := f.starter.Create(t.Context(), VerifyStart{ProjectID: f.project, Trigger: domain.VerifyTriggerProve}); !errors.Is(err, activities.ErrVerifyTargetUnknown) {
		t.Errorf("proof without an on-demand target = %v, want unknown target", err)
	}
}
