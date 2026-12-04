package configedit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
	"github.com/misarescu/frankie/workflows"
)

func modelChange(model string) File {
	return File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "anthropic/claude-opus-5-5", model, 1)}
}

// D169: a saved change is one commit on a new branch of the issue that carries
// it, with its change request, started on behalf of the person.
func TestSave(t *testing.T) {
	repo, issues := newRepo(projectFiles()), &fakeIssues{}
	e := newEditor(repo, issues)
	saved, err := e.Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5"), {Path: ".factory/workflows/gone.yaml", Delete: true}},
		BaseSHA: baseSHA, Message: "Opus is too slow for this repo."})
	if err != nil {
		t.Fatal(err)
	}
	if saved.IssueKey != "app-1" || saved.ChangeRequest != 7 || saved.ChangeRequestURL != "https://github.com/acme/app/pull/7" ||
		saved.Branch != "agent/app-1/change-role-coder" || saved.CommitSHA == "" {
		t.Errorf("saved = %+v", saved)
	}
	if len(saved.Changes) != 1 || saved.Changes[0].Action != "modify" {
		t.Errorf("changes = %+v; a file that already reads as proposed is not written", saved.Changes)
	}

	t.Run("the issue carries the change", func(t *testing.T) {
		if len(issues.created) != 1 {
			t.Fatalf("issues = %+v", issues.created)
		}
		is := issues.created[0]
		if is.Type != domain.IssueTask || is.Status != domain.IssueReady || is.CreatedBy != "ana" || is.Title != "Change role coder" ||
			!slices.Equal(is.Labels, []string{domain.LabelConfigChange, domain.LabelNoFlag}) || is.ProjectID != target.ProjectID {
			t.Errorf("issue = %+v", is)
		}
		if !strings.Contains(is.Spec, ".factory/roles/coder.yaml") || !strings.Contains(is.Spec, "Opus is too slow") || is.SourceRef != "" {
			t.Errorf("spec = %q", is.Spec)
		}
		if !slices.Equal(issues.started, []string{"ana"}) || len(issues.canceled) != 0 {
			t.Errorf("started %v, canceled %v", issues.started, issues.canceled)
		}
	})
	t.Run("one commit on a new branch from the validated head", func(t *testing.T) {
		if len(repo.commits) != 1 {
			t.Fatalf("commits = %+v", repo.commits)
		}
		c := repo.commits[0]
		if c.Branch != saved.Branch || c.Base != baseSHA || !strings.HasPrefix(c.Message, "app-1: Change role coder") || !strings.Contains(c.Message, "ana") {
			t.Errorf("commit = %+v", c)
		}
		if len(c.Files) != 1 || c.Files[0].Path != ".factory/roles/coder.yaml" || !strings.Contains(string(c.Files[0].Content), "claude-sonnet-5-5") || c.Files[0].Delete {
			t.Errorf("files = %+v", c.Files)
		}
	})
	t.Run("its change request", func(t *testing.T) {
		if len(repo.prs) != 1 {
			t.Fatalf("change requests = %+v", repo.prs)
		}
		pr := repo.prs[0]
		if pr.Head != saved.Branch || pr.Base != "main" || pr.Title != "app-1: Change role coder" || !strings.Contains(pr.Body, "ana") || !strings.Contains(pr.Body, "approves it") {
			t.Errorf("change request = %+v", pr)
		}
	})
}

// M14 done-when: a role's model changed in the editor is used by the next
// issue, and an issue already running keeps the snapshot it started with.
func TestSavedRoleModelIsUsedByTheNextIssueOnly(t *testing.T) {
	repo := newRepo(projectFiles())
	e := newEditor(repo, &fakeIssues{})
	running, err := snapshot.Resolve(t.Context(), repo, "acme/app", "main") // an issue that started before the change
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Save(t.Context(), target, "ana", SaveRequest{Files: []File{{Path: ".factory/roles/coder.yaml",
		Content: strings.Replace(coderRole, "default_model: anthropic/claude-opus-5-5", "default_harness: opencode\ndefault_model: openrouter/openai/gpt-5.6-luna\ndefault_budget_usd: 9", 1)}}}); err != nil {
		t.Fatal(err)
	}
	repo.merge() // the merge queue merges the change request

	next, err := snapshot.Resolve(t.Context(), repo, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	impl := next.Workflow.Steps[0]
	if next.Roles["coder"].DefaultModel != "openrouter/openai/gpt-5.6-luna" || impl.Agent.Harness != "opencode" || impl.BudgetUSD != 9 {
		t.Errorf("the next issue: role %+v, harness %q, budget %v", next.Roles["coder"], impl.Agent.Harness, impl.BudgetUSD)
	}
	if running.Roles["coder"].DefaultModel != "anthropic/claude-opus-5-5" || running.Workflow.Steps[0].Agent.Harness != "claude-code" || running.Workflow.Steps[0].BudgetUSD != 0 {
		t.Errorf("the running issue's snapshot changed: %+v", running.Roles["coder"])
	}
}

// M14 done-when: a workflow edited in the editor is the one the next issue runs.
func TestSavedWorkflowIsUsedByTheNextIssue(t *testing.T) {
	repo := newRepo(map[string]string{".factory/config.yaml": "workflow: default-build\n"})
	e := newEditor(repo, &fakeIssues{})
	raw, err := workflows.Raw("default-build")
	if err != nil {
		t.Fatal(err)
	}
	def := string(raw)
	edited := strings.Replace(def, "maxLoops: 3", "maxLoops: 5", 1)
	if edited == def {
		t.Fatal("default-build changed; update this test")
	}
	if _, err := e.Save(t.Context(), target, "ana", SaveRequest{Files: []File{{Path: ".factory/workflows/default-build.yaml", Content: edited}}}); err != nil {
		t.Fatal(err)
	}
	repo.merge()
	next, err := snapshot.Resolve(t.Context(), repo, "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	if next.Source != ".factory/workflows/default-build.yaml" || next.Workflow.Steps[1].Gate.OnFail.MaxLoops != 5 {
		t.Errorf("the next issue runs %s with maxLoops %d", next.Source, next.Workflow.Steps[1].Gate.OnFail.MaxLoops)
	}
}

func TestSaveRefuses(t *testing.T) {
	t.Run("a change that does not validate writes nothing", func(t *testing.T) {
		repo, issues := newRepo(projectFiles()), &fakeIssues{}
		_, err := newEditor(repo, issues).Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-haiku-5-5")}})
		var invalid *InvalidError
		if !errors.As(err, &invalid) || len(invalid.Problems) == 0 || !strings.Contains(err.Error(), "claude-haiku-5-5") {
			t.Fatalf("err = %v", err)
		}
		if len(issues.created) != 0 || len(repo.commits) != 0 || len(repo.prs) != 0 {
			t.Errorf("issues %d, commits %d, change requests %d", len(issues.created), len(repo.commits), len(repo.prs))
		}
	})
	t.Run("a change that changes nothing", func(t *testing.T) {
		repo, issues := newRepo(projectFiles()), &fakeIssues{}
		_, err := newEditor(repo, issues).Save(t.Context(), target, "ana", SaveRequest{Files: []File{{Path: ".factory/workflows/fast.yaml", Content: fastWorkflow}}})
		if !errors.Is(err, ErrNoChange) || len(issues.created) != 0 {
			t.Fatalf("err = %v, issues %d", err, len(issues.created))
		}
	})
	t.Run("a file that changed on the base branch since the editor read it", func(t *testing.T) {
		repo, issues := newRepo(projectFiles()), &fakeIssues{}
		repo.history = map[string]map[string]string{"0000000000000000000000000000000000000000": {".factory/roles/coder.yaml": strings.Replace(coderRole, "version: 7", "version: 6", 1)}}
		_, err := newEditor(repo, issues).Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5")}, BaseSHA: "0000000000000000000000000000000000000000"})
		if !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), ".factory/roles/coder.yaml") || len(issues.created) != 0 {
			t.Fatalf("err = %v", err)
		}
		// A file the editor read as it is now is not stale, whatever else moved.
		repo.history["0000000000000000000000000000000000000000"][".factory/roles/coder.yaml"] = coderRole
		if _, err := newEditor(repo, &fakeIssues{}).Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5")}, BaseSHA: "0000000000000000000000000000000000000000"}); err != nil {
			t.Errorf("an unchanged file was stale: %v", err)
		}
	})
	t.Run("a note too long", func(t *testing.T) {
		_, err := newEditor(newRepo(projectFiles()), &fakeIssues{}).Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5")}, Message: strings.Repeat("x", maxMessage+1)})
		var invalid *InvalidError
		if !errors.As(err, &invalid) {
			t.Fatalf("err = %v", err)
		}
	})
}

// What fails after the issue exists cancels it, so nothing is left ready that
// no run will pick up.
func TestSaveFailuresCancelTheIssue(t *testing.T) {
	for _, tt := range []struct {
		name string
		fail func(*fakeRepo)
		want string
	}{
		{"the commit", func(r *fakeRepo) { r.commitErr = errors.New("github: 502") }, "writing the change failed"},
		{"the change request", func(r *fakeRepo) { r.prErr = errors.New("github: 422") }, "opening the change request failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo, issues := newRepo(projectFiles()), &fakeIssues{}
			tt.fail(repo)
			if _, err := newEditor(repo, issues).Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5")}}); err == nil {
				t.Fatal("a failed save succeeded")
			}
			if len(issues.canceled) != 1 || !strings.Contains(issues.canceled[0], tt.want) || len(issues.started) != 0 {
				t.Errorf("canceled %v, started %v", issues.canceled, issues.started)
			}
		})
	}
}

func TestTitleOf(t *testing.T) {
	tests := []struct {
		paths []string
		want  string
	}{
		{[]string{".factory/workflows/a.yaml"}, "Change workflow a"},
		{[]string{".factory/workflows/a.yaml", ".factory/workflows/b.yaml"}, "Change workflows a, b"},
		{[]string{".factory/roles/coder.yaml", ".factory/roles/prompts/coder.md"}, "Change role coder"},
		// The prompt sorts before its role file; the role is named once.
		{[]string{".factory/roles/prompts/scout.md", ".factory/roles/scout.yaml"}, "Change role scout"},
		{[]string{".factory/workflows/a.yaml", ".factory/roles/coder.yaml"}, "Change workflow a and role coder"},
		{[]string{".factory/roles/a.yaml", ".factory/roles/b.yaml", ".factory/roles/c.yaml", ".factory/roles/d.yaml"}, "Change 4 roles"},
	}
	for _, tt := range tests {
		var cs []Change
		for _, p := range tt.paths {
			cs = append(cs, Change{Path: p, Action: "modify"})
		}
		if got := titleOf(cs); got != tt.want {
			t.Errorf("titleOf(%v) = %q, want %q", tt.paths, got, tt.want)
		}
	}
}

// fakeWriter writes the issue to a tracker that numbers its own issues.
type fakeWriter struct{ got []issuewrite.Request }

func (f *fakeWriter) Write(_ context.Context, req issuewrite.Request) (issuewrite.Result, error) {
	f.got = append(f.got, req)
	return issuewrite.Result{Issue: domain.Issue{ID: uuid.New(), ProjectID: req.ProjectID, Number: 12, Key: "fl-12", Status: domain.IssueDraft}}, nil
}

// D231: in a project whose tracker numbers its own issues the issue that
// carries a change is written to the tracker first, never allocated in
// Postgres, then made ready and started like a native one.
func TestSaveWritesTheIssueToATrackerThatKeysItsOwn(t *testing.T) {
	repo, issues, w := newRepo(projectFiles()), &fakeIssues{}, &fakeWriter{}
	e := newEditor(repo, issues)
	e.Writer = w
	e.Trackers = trackertest.Resolver{Tracker: trackertest.Base{ScopeName: "FL", Caps: tracker.Capabilities{OwnKeys: true}}}
	saved, err := e.Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5")}, BaseSHA: baseSHA})
	if err != nil {
		t.Fatal(err)
	}
	if len(issues.created) != 0 {
		t.Errorf("a native issue was created: %+v", issues.created)
	}
	if len(w.got) != 1 {
		t.Fatalf("written = %+v", w.got)
	}
	req := w.got[0]
	if req.Type != domain.IssueGeneric || req.CreatedBy != "ana" || req.Title != "Change role coder" || req.ProjectID != target.ProjectID ||
		!slices.Equal(req.Labels, []string{domain.LabelConfigChange, domain.LabelNoFlag}) || len(req.AcceptanceCriteria) == 0 ||
		!slices.Equal(req.FileHints, []string{".factory/roles/coder.yaml"}) || !strings.Contains(req.Body, ".factory/roles/coder.yaml") {
		t.Errorf("request = %+v", req)
	}
	if saved.IssueKey != "fl-12" || saved.Branch != "agent/fl-12/change-role-coder" {
		t.Errorf("saved = %+v; want the tracker's key", saved)
	}
	if len(issues.ready) != 1 || !slices.Equal(issues.started, []string{"ana"}) {
		t.Errorf("ready %v, started %v; want the written issue made ready and started", issues.ready, issues.started)
	}

	// A tracker that does not number its own issues leaves the issue native.
	issues2 := &fakeIssues{}
	e2 := newEditor(newRepo(projectFiles()), issues2)
	e2.Writer = w
	e2.Trackers = trackertest.Resolver{Tracker: trackertest.Base{ScopeName: "acme/app"}}
	if _, err := e2.Save(t.Context(), target, "ana", SaveRequest{Files: []File{modelChange("anthropic/claude-sonnet-5-5")}, BaseSHA: baseSHA}); err != nil {
		t.Fatal(err)
	}
	if len(issues2.created) != 1 || len(w.got) != 1 {
		t.Errorf("native issues %d, tracker writes %d; want 1 and the earlier 1", len(issues2.created), len(w.got))
	}
}
