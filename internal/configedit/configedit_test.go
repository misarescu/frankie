package configedit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

const baseSHA = "1111111111111111111111111111111111111111"

// fakeRepo is a repository with one base branch head; commits and change
// requests are recorded, not applied, unless a test applies them.
type fakeRepo struct {
	mu    sync.Mutex
	files map[string]string
	// history holds the files of earlier commits, by commit.
	history map[string]map[string]string

	commitErr, prErr error
	commits          []commitCall
	prs              []prCall
}

type commitCall struct {
	Branch, Base, Message string
	Files                 []domain.FileChange
}

type prCall struct{ Head, Base, Title, Body string }

func newRepo(files map[string]string) *fakeRepo { return &fakeRepo{files: files} }

func (r *fakeRepo) ResolveRef(_ context.Context, _, ref string) (string, error) {
	if ref != "main" && ref != baseSHA {
		return "", errors.New("unknown ref " + ref)
	}
	return baseSHA, nil
}

func (r *fakeRepo) FileAt(_ context.Context, _, path, ref string) ([]byte, bool, error) {
	files := r.files
	if ref != baseSHA {
		files = r.history[ref]
	}
	s, ok := files[path]
	return []byte(s), ok, nil
}

func (r *fakeRepo) ListFiles(context.Context, string, string) ([]string, bool, error) {
	paths := make([]string, 0, len(r.files))
	for p := range r.files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths, true, nil
}

func (r *fakeRepo) CommitFiles(_ context.Context, _, branch, base string, files []domain.FileChange, message string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.commitErr != nil {
		return "", r.commitErr
	}
	r.commits = append(r.commits, commitCall{Branch: branch, Base: base, Files: files, Message: message})
	return "2222222222222222222222222222222222222222", nil
}

func (r *fakeRepo) OpenPullRequest(_ context.Context, _, head, base, title, body string) (domain.OpenedChangeRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.prErr != nil {
		return domain.OpenedChangeRequest{}, r.prErr
	}
	r.prs = append(r.prs, prCall{Head: head, Base: base, Title: title, Body: body})
	return domain.OpenedChangeRequest{Number: 7, URL: "https://github.com/acme/app/pull/7", Head: "2222222222222222222222222222222222222222"}, nil
}

// merge applies what the last commit wrote to the base branch, as the merge
// queue's merge would.
func (r *fakeRepo) merge() {
	r.history = map[string]map[string]string{baseSHA: r.files}
	next := map[string]string{}
	for p, c := range r.files {
		next[p] = c
	}
	for _, f := range r.commits[len(r.commits)-1].Files {
		if f.Delete {
			delete(next, f.Path)
		} else {
			next[f.Path] = string(f.Content)
		}
	}
	r.files = next
}

// fakeIssues records the issue a save creates, starts and cancels.
type fakeIssues struct {
	created  []store.NewIssue
	started  []string
	canceled []string
	startErr error
	ready    []uuid.UUID
}

func (f *fakeIssues) MarkDraftsReady(_ context.Context, ids []uuid.UUID, _ string) ([]domain.Issue, error) {
	f.ready = append(f.ready, ids...)
	out := make([]domain.Issue, len(ids))
	for i, id := range ids {
		out[i] = domain.Issue{ID: id, Key: "fl-12", Number: 12, Status: domain.IssueReady}
	}
	return out, nil
}

func (f *fakeIssues) CreateIssue(_ context.Context, in store.NewIssue) (domain.Issue, error) {
	f.created = append(f.created, in)
	n := len(f.created)
	return domain.Issue{ID: uuid.New(), ProjectID: in.ProjectID, Number: n, Key: "app-" + string(rune('0'+n)), Title: in.Title, Labels: in.Labels,
		Status: in.Status, Type: in.Type}, nil
}

func (f *fakeIssues) RequestIssueStart(_ context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.started = append(f.started, by)
	return make([]domain.Issue, len(ids)), nil
}

func (f *fakeIssues) CancelIssue(_ context.Context, _ uuid.UUID, by, reason string) ([]domain.Issue, error) {
	f.canceled = append(f.canceled, by+": "+reason)
	return nil, nil
}

// served are the platform's models in these tests.
var served = Models{
	Providers: config.Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5", "claude-opus-5-5"}}, {Name: "openrouter", Kind: "openrouter", Models: []string{"openai/gpt-5.6-luna"}}},
	Default:   "anthropic/claude-sonnet-5-5",
}

func newEditor(r *fakeRepo, is *fakeIssues) *Editor {
	return &Editor{Repo: r, Issues: is, Models: func(context.Context) (Models, error) { return served, nil }}
}

var target = Target{ProjectID: uuid.MustParse("0198f2a4-1111-7000-8000-000000000001"), Repo: "acme/app", BaseBranch: "main"}

const fastWorkflow = "name: fast\nversion: 1\nsteps:\n  - id: implement\n    agent: {role: coder}\n  - id: checks\n    gate: {type: command}\n"

const coderRole = "name: coder\nversion: 7\nsystem_prompt_file: prompts/coder.md\ndefault_model: anthropic/claude-opus-5-5\n"

func projectFiles() map[string]string {
	return map[string]string{
		".factory/config.yaml":            "workflows: {bug: fast}\n",
		".factory/workflows/fast.yaml":    fastWorkflow,
		".factory/roles/coder.yaml":       coderRole,
		".factory/roles/prompts/coder.md": "Write Go like we do.\n",
	}
}

func byName[T interface{ GetName() string }](xs []T, name string) (T, bool) {
	for _, x := range xs {
		if x.GetName() == name {
			return x, true
		}
	}
	var zero T
	return zero, false
}

func (w Workflow) GetName() string { return w.Name }
func (r Role) GetName() string     { return r.Name }

// D169: the editor lists what runs resolve, the repo's own files before the
// platform's.
func TestView(t *testing.T) {
	e := newEditor(newRepo(projectFiles()), &fakeIssues{})
	v, err := e.View(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	if v.BaseSHA != baseSHA || v.BaseBranch != "main" || v.Incomplete {
		t.Errorf("view = %s %s incomplete %v", v.BaseSHA, v.BaseBranch, v.Incomplete)
	}

	t.Run("workflows: built-ins and the repo's", func(t *testing.T) {
		var names []string
		for _, w := range v.Workflows {
			names = append(names, w.Name)
		}
		for _, want := range []string{"feature", "bug-fix", "build-e2e", "flag-cleanup", "config-change", "fast"} {
			if !slices.Contains(names, want) {
				t.Errorf("workflows = %v, missing %s", names, want)
			}
		}
		if !slices.IsSorted(names) {
			t.Errorf("workflows are not sorted: %v", names)
		}
		fast, _ := byName(v.Workflows, "fast")
		if fast.Source != "repo" || fast.Builtin || fast.YAML != fastWorkflow || fast.Parsed == nil || fast.Error != "" || fast.Path != ".factory/workflows/fast.yaml" {
			t.Errorf("fast = %+v", fast)
		}
		if got := fast.Parsed.Steps[0].Agent.Harness; got != "claude-code" {
			t.Errorf("the parsed form has every default explicit: harness %q", got)
		}
		if !slices.Equal(fast.UsedFor, []string{"bug issues"}) || !slices.Equal(fast.Roles, []string{"coder"}) {
			t.Errorf("fast used for %v, roles %v", fast.UsedFor, fast.Roles)
		}
		def, _ := byName(v.Workflows, "feature")
		if def.Source != "built-in" || !def.Builtin || !strings.Contains(def.YAML, "name: feature") || !slices.Contains(def.UsedFor, "issues") {
			t.Errorf("feature = %+v", def)
		}
		cc, _ := byName(v.Workflows, "config-change")
		if !slices.Equal(cc.UsedFor, []string{"issues labelled config-change"}) {
			t.Errorf("config-change used for %v", cc.UsedFor)
		}
	})

	t.Run("roles: the repo's coder replaces the built-in one", func(t *testing.T) {
		coder, ok := byName(v.Roles, "coder")
		if !ok || coder.Source != "repo" || !coder.Builtin || coder.PromptPath != "prompts/coder.md" || coder.Prompt != "Write Go like we do.\n" {
			t.Fatalf("coder = %+v", coder)
		}
		if coder.Parsed == nil || coder.Parsed.DefaultModel != "anthropic/claude-opus-5-5" || coder.Parsed.Version != 7 {
			t.Errorf("coder parsed = %+v", coder.Parsed)
		}
		if !slices.Equal(coder.UsedBy, []string{"fast"}) && !slices.Contains(coder.UsedBy, "fast") {
			t.Errorf("coder used by %v", coder.UsedBy)
		}
		rev, _ := byName(v.Roles, "code-reviewer")
		if rev.Source != "built-in" || rev.PromptPath != "prompts/code-reviewer.md" || rev.Prompt == "" || rev.Parsed.OutputContract != config.ContractReviewVerdict {
			t.Errorf("code-reviewer = %+v", rev)
		}
	})
}

// A definition the platform cannot run is listed with why, and its steps still parse.
func TestViewShowsABrokenDefinition(t *testing.T) {
	files := projectFiles()
	files[".factory/workflows/fast.yaml"] = strings.Replace(fastWorkflow, "role: coder", "role: ghost", 1)
	files[".factory/workflows/syntax.yaml"] = "name: syntax\nversion: 1\nsteps: [\n"
	v, err := newEditor(newRepo(files), &fakeIssues{}).View(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	fast, _ := byName(v.Workflows, "fast")
	if !strings.Contains(fast.Error, "ghost") || fast.Parsed == nil || !slices.Equal(fast.Roles, []string{"ghost"}) {
		t.Errorf("fast = error %q, parsed %v, roles %v", fast.Error, fast.Parsed != nil, fast.Roles)
	}
	syntax, _ := byName(v.Workflows, "syntax")
	if syntax.Error == "" || syntax.Parsed != nil {
		t.Errorf("syntax = %+v", syntax)
	}
}

func TestViewWithoutAFactoryDirectory(t *testing.T) {
	v, err := newEditor(newRepo(map[string]string{"README.md": "x"}), &fakeIssues{}).View(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range v.Workflows {
		if w.Source != "built-in" || w.Error != "" {
			t.Errorf("%s: %s %q", w.Name, w.Source, w.Error)
		}
	}
	def, _ := byName(v.Workflows, "feature")
	bug, _ := byName(v.Workflows, "bug-fix")
	if !slices.Equal(def.UsedFor, []string{"issues"}) || !slices.Equal(bug.UsedFor, []string{"bug issues"}) {
		t.Errorf("feature used for %v, bug-fix %v", def.UsedFor, bug.UsedFor)
	}
}

// M21 (D269): a project that names the old default-build uses feature, and a
// repo's own default-build file is the one it runs.
func TestUsedForKnowsTheOldDefaultName(t *testing.T) {
	for _, tc := range []struct {
		name     string
		project  config.Project
		workflow string
		want     []string
	}{
		{"no setting: the default", config.Project{}, "feature", []string{"issues"}},
		{"the old name set", config.Project{Workflow: "default-build"}, "feature", []string{"issues"}},
		{"the old name set, repo file under it", config.Project{Workflow: "default-build"}, "default-build", []string{"issues"}},
		{"a type set to the old name", config.Project{Workflows: map[string]string{"task": "default-build"}}, "feature", []string{"issues", "task issues"}},
		{"no setting: a repo's old file is not used", config.Project{}, "default-build", []string{}},
	} {
		if got := usedFor(tc.project, tc.workflow); !slices.Equal(got, tc.want) {
			t.Errorf("%s: usedFor = %v, want %v", tc.name, got, tc.want)
		}
	}
}
