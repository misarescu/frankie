package controlplane

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

type repoFiles struct {
	files map[string]string
	err   error
}

func (r repoFiles) ResolveRef(context.Context, string, string) (string, error) { return "sha", r.err }

func (r repoFiles) FileAt(_ context.Context, _, path, _ string) ([]byte, bool, error) {
	s, ok := r.files[path]
	return []byte(s), ok, nil
}

const runnableDefinition = `name: fast
version: 1
steps:
  - id: implement
    agent: {role: coder}
  - id: checks
    gate: {type: command, onFail: {goto: implement, maxLoops: 2}}
  - id: open
    action: change-request.open
`

func TestChooseWorkflow(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-9", Repo: "acme/app", BaseBranch: "main"}
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	tests := []struct {
		name      string
		files     map[string]string
		wantError string // the snapshot error the run will fail with
	}{
		{"no workflow selected runs feature", map[string]string{".factory/config.yaml": "services: [postgres:17]\n"}, ""},
		{"a runnable workflow runs on Interpret", map[string]string{".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": runnableDefinition}, ""},
		{"an invalid selection fails on the run", map[string]string{".factory/config.yaml": "workflow: nope\n"}, "neither in .factory/workflows nor built in"},
		{"a definition with an action that does not exist yet fails on the run", map[string]string{".factory/config.yaml": "workflow: shipping\n",
			".factory/workflows/shipping.yaml": strings.Replace(runnableDefinition, "name: fast", "name: shipping", 1) + "  - id: ship\n    action: release.create\n"}, `"release.create" is not available yet`},
		{"a model the gateway does not serve fails on the run", map[string]string{".factory/config.yaml": "workflow: fast\n",
			".factory/workflows/fast.yaml": strings.Replace(runnableDefinition, "{role: coder}", "{role: coder, model: anthropic/claude-opus-5-5}", 1)},
			"the platform does not serve this workflow's models: steps[0].agent: model anthropic/claude-opus-5-5 is not served"},
		{"M20 a suite that names its repository runs", map[string]string{".factory/config.yaml": "checks:\n  unit: {run: go test ./..., repos: [acme/app]}\n"}, ""},
		{"M20 a suite that names another repository fails on the run", map[string]string{".factory/config.yaml": "checks:\n  unit: {run: go test ./..., repos: [acme/other]}\n"},
			`checks.unit: repos: "acme/other" is not a repository of the project`},
		{"a repo role defaulting to an unserved model fails on the run", map[string]string{".factory/roles/coder.yaml": "name: coder\nversion: 1\nsystem_prompt_file: c.md\ndefault_model: anthropic/claude-haiku-5-5\n",
			".factory/roles/c.md": "Code.\n"}, "role coder default model anthropic/claude-haiku-5-5 is not served"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf, arg, err := chooseWorkflow(t.Context(), repoFiles{files: tt.files}, models, false, nil, in)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := arg.(workflow.InterpretInput)
			if reflect.ValueOf(wf).Pointer() != reflect.ValueOf(workflow.Interpret).Pointer() || !ok || !reflect.DeepEqual(got.Issue, in) {
				t.Fatalf("wf = %v, arg = %+v; want Interpret", wf, arg)
			}
			if tt.wantError == "" && (got.Snapshot.Error != "" || got.Snapshot.Workflow.Name == "") {
				t.Errorf("snapshot = %+v", got.Snapshot)
			}
			if tt.wantError != "" && !strings.Contains(got.Snapshot.Error, tt.wantError) {
				t.Errorf("snapshot error = %q, want %q", got.Snapshot.Error, tt.wantError)
			}
		})
	}

	t.Run("a read failure is retried by the next poll", func(t *testing.T) {
		if _, _, err := chooseWorkflow(t.Context(), repoFiles{err: errors.New("github: 502")}, models, false, nil, in); err == nil {
			t.Fatal("no error")
		}
	})
}

// laterProviders is a ProviderSource whose providers change between run starts.
type laterProviders struct {
	ps  config.Providers
	err error
}

func (l *laterProviders) Providers(context.Context) (config.Providers, error) { return l.ps, l.err }

// M14, D166: the providers are read as each run starts, so one added in the UI
// serves the next run with no restart, and the platform default model is
// checked then, not when the control plane boots.
func TestChooseWorkflowReadsProvidersAtStart(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-9", Repo: "acme/app", BaseBranch: "main"}
	src := &laterProviders{}
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: src}
	files := repoFiles{files: map[string]string{}}
	snapshotError := func() string {
		t.Helper()
		_, arg, err := chooseWorkflow(t.Context(), files, models, false, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		return arg.(workflow.InterpretInput).Snapshot.Error
	}

	if got := snapshotError(); !strings.Contains(got, "platform default model anthropic/claude-sonnet-5-5 is not served") || !strings.Contains(got, "none configured") {
		t.Errorf("no provider: snapshot error = %q", got)
	}
	src.ps = config.Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}
	if got := snapshotError(); got != "" {
		t.Errorf("after a provider is added: snapshot error = %q", got)
	}
	src.ps = nil
	if got := snapshotError(); got == "" {
		t.Error("a removed provider still serves the next run")
	}

	// A failing read is retried by the next poll, not recorded as the run's error.
	src.err = errors.New("database down")
	if _, _, err := chooseWorkflow(t.Context(), files, models, false, nil, in); err == nil || !strings.Contains(err.Error(), "model providers") {
		t.Errorf("err = %v", err)
	}
	// Without a source nothing is checked against it.
	if _, arg, err := chooseWorkflow(t.Context(), files, Models{Default: models.Default}, false, nil, in); err != nil ||
		!strings.Contains(arg.(workflow.InterpretInput).Snapshot.Error, "not served") {
		t.Errorf("no source: %v, %+v", err, arg)
	}
}

// M5.2 (D80): the hosts a project adds reach the run's activities, read at
// start; a deployment that does not allow them fails the run with the reason.
func TestChooseWorkflowEgress(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-1", Repo: "acme/app", BaseBranch: "main"}
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	files := repoFiles{files: map[string]string{".factory/config.yaml": "egress: {allow: [nodejs.org]}\n"}}

	_, arg, err := chooseWorkflow(t.Context(), files, models, true, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	got := arg.(workflow.InterpretInput)
	if got.Snapshot.Error != "" || !reflect.DeepEqual(got.Issue.EgressAllow, []string{"nodejs.org"}) {
		t.Errorf("allowed: issue egress %v, snapshot error %q", got.Issue.EgressAllow, got.Snapshot.Error)
	}

	_, arg, err = chooseWorkflow(t.Context(), files, models, false, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	got = arg.(workflow.InterpretInput)
	if !strings.Contains(got.Snapshot.Error, "egressProxy.projectAllow") || got.Issue.EgressAllow != nil {
		t.Errorf("refused: issue egress %v, snapshot error %q", got.Issue.EgressAllow, got.Snapshot.Error)
	}

	_, arg, _ = chooseWorkflow(t.Context(), repoFiles{files: map[string]string{}}, models, false, nil, in)
	if got := arg.(workflow.InterpretInput); got.Snapshot.Error != "" || got.Issue.EgressAllow != nil {
		t.Errorf("no hosts: %+v", got)
	}
}

// M6 (D92): the project's merge approval, overridden by the issue's labels,
// is fixed in the snapshot when the run starts.
func TestChooseWorkflowMergeApproval(t *testing.T) {
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	required := repoFiles{files: map[string]string{".factory/config.yaml": "mergeApproval: required\n"}}
	tests := []struct {
		name   string
		files  repoFiles
		labels []string
		want   bool
	}{
		{"off by default", repoFiles{files: map[string]string{}}, nil, false},
		{"the project requires it", required, []string{"factory"}, true},
		{"a label lifts it", required, []string{config.LabelNoMergeApproval}, false},
		{"a label asks for it", repoFiles{files: map[string]string{}}, []string{config.LabelNeedsMergeApproval}, true},
	}
	for _, tt := range tests {
		in := activities.IssueRunInput{IssueKey: "gc-1", Repo: "acme/app", BaseBranch: "main", Labels: tt.labels}
		_, arg, err := chooseWorkflow(t.Context(), tt.files, models, false, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		if got := arg.(workflow.InterpretInput).Snapshot; got.Error != "" || got.MergeApproval != tt.want {
			t.Errorf("%s: merge approval %v (error %q), want %v", tt.name, got.MergeApproval, got.Error, tt.want)
		}
	}
}

// M13 (D163): an issue labelled flag-cleanup runs the flag-cleanup workflow,
// as the run input's labels say.
func TestChooseWorkflowForFlagCleanup(t *testing.T) {
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	for labels, want := range map[string]string{"factory": "feature", "factory flag-cleanup": "flag-cleanup", "factory no-flag verify-map": "verify-map", "factory no-flag verify-maintain": "verify-maintain"} {
		in := activities.IssueRunInput{IssueKey: "gc-31", Repo: "acme/app", BaseBranch: "main", Type: "task", Labels: strings.Fields(labels)}
		_, arg, err := chooseWorkflow(t.Context(), repoFiles{files: map[string]string{}}, models, false, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		if s := arg.(workflow.InterpretInput).Snapshot; s.Error != "" || s.Workflow.Name != want {
			t.Errorf("labels %q: workflow %q, error %q; want %s", labels, s.Workflow.Name, s.Error, want)
		}
	}
}

// M6 (D96): a bug runs bug-fix without any project setting; a task does not.
func TestChooseWorkflowForBugs(t *testing.T) {
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	for typ, want := range map[string]string{"bug": "bug-fix", "task": "feature"} {
		in := activities.IssueRunInput{IssueKey: "gc-79", Repo: "acme/app", BaseBranch: "main", Type: typ}
		_, arg, err := chooseWorkflow(t.Context(), repoFiles{files: map[string]string{}}, models, false, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		if s := arg.(workflow.InterpretInput).Snapshot; s.Error != "" || s.Workflow.Name != want {
			t.Errorf("%s: workflow %q, error %q; want %s", typ, s.Workflow.Name, s.Error, want)
		}
	}
}

// reposFiles serves each repository its own files, at a commit named after it.
type reposFiles map[string]map[string]string

func (r reposFiles) ResolveRef(_ context.Context, repo, _ string) (string, error) {
	return "sha-" + repo, nil
}

func (r reposFiles) FileAt(_ context.Context, repo, path, _ string) ([]byte, bool, error) {
	s, ok := r[repo][path]
	return []byte(s), ok, nil
}

// M15 (D175): an issue across repositories is run on the primary's definition,
// and what a member adds is its base commit, its protected paths and its egress
// hosts, fixed when the run starts; every pod of the run reaches the hosts of
// all of them.
func TestChooseWorkflowAcrossRepositories(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-1", Repo: "acme/app", BaseBranch: "main", Repos: []activities.RepoRef{
		{FullName: "acme/app", BaseBranch: "main", Primary: true}, {FullName: "acme/mobile", BaseBranch: "develop"}}}
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	files := reposFiles{
		"acme/app": {".factory/config.yaml": "workflow: fast\negress: {allow: [nodejs.org]}\n", ".factory/workflows/fast.yaml": runnableDefinition},
		"acme/mobile": {
			".factory/config.yaml":          "workflow: not-the-one\negress: {allow: [registry.npmjs.org, nodejs.org]}\n",
			".factory/protected-paths.yaml": "paths:\n  - ios/Signing/**\n",
		},
	}
	_, arg, err := chooseWorkflow(t.Context(), files, models, true, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	got := arg.(workflow.InterpretInput)
	s := got.Snapshot
	if s.Error != "" || s.Workflow.Name != "fast" {
		t.Fatalf("snapshot = %+v: the primary's definition runs, whatever a member's config selects", s)
	}
	if len(s.Members) != 2 || s.Members[0].Repo != "acme/app" || s.Members[0].BaseSHA != "sha-acme/app" ||
		s.Members[1].Repo != "acme/mobile" || s.Members[1].BaseSHA != "sha-acme/mobile" {
		t.Errorf("members = %+v", s.Members)
	}
	if !slices.Contains(s.Members[1].ProtectedPaths, "ios/Signing/**") || slices.Contains(s.ProtectedPaths, "ios/Signing/**") {
		t.Errorf("protected paths: member %v, primary %v; each repository has its own", s.Members[1].ProtectedPaths, s.ProtectedPaths)
	}
	if want := []string{"nodejs.org", "registry.npmjs.org"}; !reflect.DeepEqual(got.Issue.EgressAllow, want) {
		t.Errorf("egress = %v, want the project's and the member's hosts once: %v", got.Issue.EgressAllow, want)
	}

	// A deployment that lets projects add no hosts refuses a member's too.
	files["acme/app"][".factory/config.yaml"] = "workflow: fast\n"
	_, arg, _ = chooseWorkflow(t.Context(), files, models, false, nil, in)
	if e := arg.(workflow.InterpretInput).Snapshot.Error; !strings.Contains(e, "egressProxy.projectAllow") {
		t.Errorf("snapshot error = %q, want the egress refusal", e)
	}

	// A member's broken protected paths fail the run with the reason, not the start.
	files["acme/mobile"][".factory/protected-paths.yaml"] = "paths: [\"[\"]\n"
	_, arg, err = chooseWorkflow(t.Context(), files, models, true, nil, in)
	if err != nil || !strings.Contains(arg.(workflow.InterpretInput).Snapshot.Error, "acme/mobile") {
		t.Errorf("invalid member: %v, snapshot error %q", err, arg.(workflow.InterpretInput).Snapshot.Error)
	}
}

// One repository is a run as it always was.
func TestChooseWorkflowOfOneRepositoryHasNoMembers(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-1", Repo: "acme/app", BaseBranch: "main"}
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	_, arg, err := chooseWorkflow(t.Context(), repoFiles{files: map[string]string{}}, models, false, nil, in)
	if err != nil || arg.(workflow.InterpretInput).Snapshot.Members != nil {
		t.Errorf("%v, members %+v", err, arg.(workflow.InterpretInput).Snapshot.Members)
	}
}

// M15.1, D189: the run of an issue made in a repository of its own is
// snapshotted from that repository's `.factory/`: its workflow, its commit, and
// the hosts its own configuration adds.
func TestChooseWorkflowOfAnIssueInItsOwnRepository(t *testing.T) {
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	files := reposFiles{
		"acme/app": {".factory/config.yaml": "workflow: fast\n", ".factory/workflows/fast.yaml": runnableDefinition},
		"acme/mobile": {".factory/config.yaml": "workflow: mobile\negress:\n  allow: [pub.dev]\n",
			".factory/workflows/mobile.yaml": strings.Replace(runnableDefinition, "name: fast", "name: mobile", 1)},
	}
	in := activities.IssueRunInput{IssueKey: "app-4", Repo: "acme/mobile", BaseBranch: "develop"}
	_, arg, err := chooseWorkflow(t.Context(), files, models, true, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	got := arg.(workflow.InterpretInput)
	if got.Snapshot.Error != "" || got.Snapshot.Workflow.Name != "mobile" || got.Snapshot.BaseSHA != "sha-acme/mobile" || len(got.Snapshot.Members) != 0 {
		t.Errorf("snapshot = %+v, want the mobile repository's own workflow and commit, no members", got.Snapshot)
	}
	if !slices.Equal(got.Issue.EgressAllow, []string{"pub.dev"}) {
		t.Errorf("egress hosts = %v, want the mobile repository's own", got.Issue.EgressAllow)
	}
}

// D195: the project's settings of an issue made in a member repository come
// from the primary's configuration (D175), not the member's; its workflow and
// egress hosts from the member's.
func TestChooseWorkflowTakesProjectSettingsFromThePrimary(t *testing.T) {
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	files := reposFiles{
		"acme/app": {".factory/config.yaml": "mergeApproval: required\nbudgets: {issueUSD: 12}\nmerge: {method: rebase}\negress: {allow: [nodejs.org]}\n"},
		"acme/mobile": {".factory/config.yaml": "workflow: mobile\nbudgets: {issueUSD: 1}\nmerge: {method: merge}\negress: {allow: [pub.dev]}\n",
			".factory/workflows/mobile.yaml": strings.Replace(runnableDefinition, "name: fast", "name: mobile", 1)},
	}
	in := activities.IssueRunInput{IssueKey: "app-4", Repo: "acme/mobile", BaseBranch: "develop", PrimaryRepo: "acme/app", PrimaryBaseBranch: "main"}
	_, arg, err := chooseWorkflow(t.Context(), files, models, true, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	got := arg.(workflow.InterpretInput)
	snap := got.Snapshot
	if snap.Error != "" || snap.Workflow.Name != "mobile" || snap.BaseSHA != "sha-acme/mobile" {
		t.Fatalf("snapshot = %+v, want the mobile repository's workflow and commit", snap)
	}
	if !snap.MergeApproval || snap.IssueBudgetUSD != 12 || snap.MergeMethod != domain.MergeRebase {
		t.Errorf("merge approval %v, budget %v, merge method %v; want the primary's (required, 12, rebase)", snap.MergeApproval, snap.IssueBudgetUSD, snap.MergeMethod)
	}
	if !slices.Equal(got.Issue.EgressAllow, []string{"pub.dev"}) {
		t.Errorf("egress hosts = %v, want the mobile repository's own", got.Issue.EgressAllow)
	}
}

// M15.1, D189: the change request of an issue made in another repository than
// its source issue's names no issue number, which would be that repository's.
func TestClosedSourceNumber(t *testing.T) {
	tests := []struct {
		name string
		in   activities.IssueRunInput
		want int
	}{
		{"the repository the issue lives in", activities.IssueRunInput{Repo: "acme/app", SourceURL: "https://github.com/acme/app/issues/7"}, 7},
		{"case is ignored", activities.IssueRunInput{Repo: "Acme/App", SourceURL: "https://github.com/acme/app/issues/7"}, 7},
		{"another repository", activities.IssueRunInput{Repo: "acme/mobile", SourceURL: "https://github.com/acme/app/issues/7"}, 0},
		{"a native issue", activities.IssueRunInput{Repo: "acme/app"}, 0},
		{"a Jira issue", activities.IssueRunInput{Repo: "acme/app", SourceURL: "jira:10042"}, 0},
		{"a Linear issue", activities.IssueRunInput{Repo: "acme/app", SourceURL: "linear:8f1c2d"}, 0},
	}
	for _, tt := range tests {
		if got := closedSourceNumber(tt.in); got != tt.want {
			t.Errorf("%s: closedSourceNumber = %d, want %d", tt.name, got, tt.want)
		}
	}
}

type fakeRoleSizes struct {
	sizes map[string]sizing.Size
	err   error
}

func (f fakeRoleSizes) RoleSizesForIssue(context.Context, uuid.UUID) (map[string]sizing.Size, error) {
	return f.sizes, f.err
}

// M21, D276: a run's snapshot takes the project's sizes as the run starts, held
// to the platform's cap; none, a failed snapshot and a read failure are told apart.
func TestWithRoleSizes_M21(t *testing.T) {
	issueID := uuid.NewString()
	podMax := sizing.Cap{CPU: resource.MustParse("2"), Memory: resource.MustParse("3Gi")}
	input := workflow.InterpretInput{Snapshot: snapshot.Snapshot{BaseSHA: "abc"}}
	sized := fakeRoleSizes{sizes: map[string]sizing.Size{
		"coder":    {CPURequest: "500m", CPULimit: "1", Memory: "2Gi"},
		"reviewer": {CPURequest: "1", CPULimit: "4", Memory: "6Gi"}, // above a cap lowered since it was saved
		"broken":   {CPURequest: "lots", CPULimit: "1", Memory: "1Gi"},
	}}

	got, err := withRoleSizes(t.Context(), input, sized, issueID, podMax)
	if err != nil {
		t.Fatal(err)
	}
	sizes := got.(workflow.InterpretInput).Snapshot.RoleSizes
	if len(sizes) != 2 || sizes["coder"] != (sizing.Size{CPURequest: "500m", CPULimit: "1", Memory: "2Gi"}) ||
		sizes["reviewer"] != (sizing.Size{CPURequest: "1", CPULimit: "2", Memory: "3Gi"}) {
		t.Errorf("sizes = %+v; want the coder's, the reviewer's held to the cap, and not the broken one", sizes)
	}

	if got, err := withRoleSizes(t.Context(), input, fakeRoleSizes{}, issueID, podMax); err != nil || got.(workflow.InterpretInput).Snapshot.RoleSizes != nil {
		t.Errorf("a project with no sizes: %+v, %v", got, err)
	}
	failed := workflow.InterpretInput{Snapshot: snapshot.Snapshot{Error: "invalid"}}
	if got, err := withRoleSizes(t.Context(), failed, sized, issueID, podMax); err != nil || got.(workflow.InterpretInput).Snapshot.RoleSizes != nil {
		t.Errorf("a failed snapshot: %+v, %v", got, err)
	}
	if _, err := withRoleSizes(t.Context(), input, fakeRoleSizes{err: errors.New("db down")}, issueID, podMax); err == nil {
		t.Error("a read failure was swallowed: intake must retry on its next poll")
	}
	if got, err := withRoleSizes(t.Context(), "not interpret input", sized, issueID, podMax); err != nil || got != "not interpret input" {
		t.Errorf("another workflow's input: %v, %v", got, err)
	}
}

// M21 (D276): a refinement starts with the project's size for the refiner in
// its snapshot.
func TestStartRefinementTakesTheProjectsSizes_M21(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-9", IssueID: uuid.NewString(), Repo: "acme/app", BaseBranch: "main", Type: "story"}
	size := sizing.Size{CPURequest: "250m", CPULimit: "1", Memory: "1Gi"}
	c := &fakeTemporal{}
	st := temporalStarter{c: c, files: repoFiles{files: map[string]string{}}, sizes: fakeRoleSizes{sizes: map[string]sizing.Size{"refiner": size}},
		podMax: sizing.Cap{CPU: resource.MustParse("2"), Memory: resource.MustParse("4Gi")}}
	if err := st.StartRefinement(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	got, ok := c.arg.(workflow.RefineInput)
	if !ok || got.Snapshot.RoleSizes["refiner"] != size {
		t.Errorf("started %+v, want the refiner's size %+v", c.arg, size)
	}
}
