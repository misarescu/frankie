package controlplane

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.temporal.io/sdk/client"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
	"github.com/misarescu/frankie/workflows"
)

// listedFiles is repoFiles that also lists its files, as the git router does.
type listedFiles struct{ repoFiles }

func (l listedFiles) ListFiles(context.Context, string, string) ([]string, bool, error) {
	paths := make([]string, 0, len(l.files))
	for p := range l.files {
		paths = append(paths, p)
	}
	return paths, true, nil
}

// fakeTemporal records the workflow a starter starts.
type fakeTemporal struct {
	client.Client
	opts client.StartWorkflowOptions
	wf   any
	arg  any
}

func (f *fakeTemporal) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, wf any, args ...any) (client.WorkflowRun, error) {
	f.opts, f.wf, f.arg = opts, wf, args[0]
	return nil, nil
}

const notSelectable = `name: %s
version: 9
steps:
  - id: implement
    agent: {role: coder}
  - id: open
    action: change-request.open
`

// M21 (D270): triage starts as the Triage workflow with the issue's candidates,
// the fallback and the triage role's snapshot, and not at all when the
// repository offers fewer than two workflows to pick between.
func TestStartTriage(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-9", IssueID: "id", Repo: "acme/app", BaseBranch: "main", Type: "bug",
		Repos: []activities.RepoRef{{FullName: "acme/app", BaseBranch: "main", Primary: true}, {FullName: "acme/mobile", BaseBranch: "main"}}}
	served := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{
		{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}, {Name: "gemini", Kind: "gemini", Models: []string{"gemini-4-neon"}}}}
	start := func(files map[string]string, models Models) (bool, *fakeTemporal, error) {
		c := &fakeTemporal{}
		ok, err := temporalStarter{c: c, files: listedFiles{repoFiles{files: files}}, models: models}.StartTriage(t.Context(), in)
		return ok, c, err
	}

	t.Run("two or more candidates start the Triage workflow", func(t *testing.T) {
		ok, c, err := start(map[string]string{".factory/workflows/docs.yaml": strings.NewReplacer("%s", "docs", "version: 9", "version: 1\nselectable: true\ndescription: Docs only.").Replace(notSelectable)}, served)
		if err != nil || !ok {
			t.Fatalf("started %v, %v", ok, err)
		}
		got, isTriage := c.arg.(workflow.TriageInput)
		if !isTriage || c.opts.ID != "triage-gc-9" || c.opts.TaskQueue != workflow.TaskQueue {
			t.Fatalf("started %+v %+v", c.opts, c.arg)
		}
		if got.Snapshot.Version() != "triage@1" || got.Snapshot.Error != "" || got.Fallback != "bug-fix" || len(got.Issue.Repos) != 0 {
			t.Errorf("input = %+v", got)
		}
		var names []string
		for _, cand := range got.Issue.TriageCandidates {
			names = append(names, cand.Name)
		}
		if !strings.Contains(strings.Join(names, ","), "docs") || !strings.Contains(strings.Join(names, ","), "feature") {
			t.Errorf("candidates = %v", names)
		}
	})
	t.Run("fewer than two candidates start nothing", func(t *testing.T) {
		// The repo turns off every built-in workflow triage may pick.
		files := map[string]string{}
		for _, name := range workflows.Names() {
			files[".factory/workflows/"+name+".yaml"] = strings.Replace(notSelectable, "%s", name, 1)
		}
		ok, c, err := start(files, served)
		if err != nil || ok || c.wf != nil {
			t.Fatalf("started %v, %v, workflow %v", ok, err, c.wf)
		}
	})
	t.Run("an invalid configuration starts nothing: the run fails with it", func(t *testing.T) {
		ok, c, err := start(map[string]string{".factory/config.yaml": "nope: 1\n"}, served)
		if err != nil || ok || c.wf != nil {
			t.Fatalf("started %v, %v", ok, err)
		}
	})
	t.Run("a platform that does not serve triage's model still starts it, failed with the reason", func(t *testing.T) {
		ok, c, err := start(map[string]string{}, Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{
			{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}})
		if err != nil || !ok {
			t.Fatalf("started %v, %v", ok, err)
		}
		got := c.arg.(workflow.TriageInput)
		if !strings.Contains(got.Snapshot.Error, "does not serve triage's model") || got.Fallback != "bug-fix" || len(got.Issue.TriageCandidates) < 2 {
			t.Errorf("input = %+v", got)
		}
	})
	t.Run("the project's size for the triage role reaches its snapshot", func(t *testing.T) {
		// M21 (D276): a size set for triage was ignored, the pod took the
		// chart's read-only size.
		c := &fakeTemporal{}
		sized := in
		sized.IssueID = uuid.NewString()
		size := sizing.Size{CPURequest: "200m", CPULimit: "1", Memory: "512Mi"}
		ok, err := temporalStarter{c: c, files: listedFiles{repoFiles{files: map[string]string{}}}, models: served,
			sizes: fakeRoleSizes{sizes: map[string]sizing.Size{"triage": size}}, podMax: sizing.Cap{CPU: resource.MustParse("2"), Memory: resource.MustParse("4Gi")}}.StartTriage(t.Context(), sized)
		if err != nil || !ok {
			t.Fatalf("started %v, %v", ok, err)
		}
		if got := c.arg.(workflow.TriageInput).Snapshot.RoleSizes["triage"]; got != size {
			t.Errorf("triage size = %+v, want %+v", got, size)
		}
	})
	t.Run("a read failure is retried by the scheduler", func(t *testing.T) {
		c := &fakeTemporal{}
		if _, err := (temporalStarter{c: c, files: listedFiles{repoFiles{err: context.DeadlineExceeded}}, models: served}).StartTriage(t.Context(), in); err == nil {
			t.Fatal("no error")
		}
	})
}

// M21 (D270): the workflow triage picked is the run's workflow; a label still
// wins over it.
func TestChooseWorkflowTakesTheTriagePick(t *testing.T) {
	models := Models{Default: "anthropic/claude-sonnet-5-5", Providers: config.StaticProviders{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5"}}}}
	for _, tc := range []struct {
		name   string
		typ    string
		picked string
		labels []string
		want   string
	}{
		{"a pick over the default for the type", "bug", "feature", nil, "feature"},
		{"no pick: the default for the type", "bug", "", nil, "bug-fix"},
		{"a label over the pick", "task", "feature", []string{"workflow:bug-fix"}, "bug-fix"},
	} {
		in := activities.IssueRunInput{IssueKey: "gc-9", Repo: "acme/app", BaseBranch: "main", Type: tc.typ, Workflow: tc.picked, Labels: tc.labels}
		_, arg, err := chooseWorkflow(t.Context(), repoFiles{files: map[string]string{}}, models, false, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		if s := arg.(workflow.InterpretInput).Snapshot; s.Error != "" || s.Workflow.Name != tc.want {
			t.Errorf("%s: workflow %q, error %q; want %s", tc.name, s.Workflow.Name, s.Error, tc.want)
		}
	}
}
