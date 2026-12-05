package configedit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
)

func validate(t *testing.T, files map[string]string, change ...File) Result {
	t.Helper()
	res, err := newEditor(newRepo(files), &fakeIssues{}).Validate(t.Context(), target, change)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func problemAt(res Result, path string) string {
	for _, p := range res.Problems {
		if p.Path == path {
			return p.Message
		}
	}
	return ""
}

// D169: a change is validated the way a run's snapshot would.
func TestValidate(t *testing.T) {
	t.Run("a role's new model passes and is a change", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "claude-opus-5-5", "claude-sonnet-5-5", 1)})
		if !res.OK || len(res.Problems) != 0 || res.BaseSHA != baseSHA {
			t.Fatalf("result = %+v", res)
		}
		if len(res.Changes) != 1 || res.Changes[0] != (Change{Path: ".factory/roles/coder.yaml", Action: "modify"}) {
			t.Errorf("changes = %+v", res.Changes)
		}
		if p := res.Parsed[".factory/roles/coder.yaml"]; p.Role == nil || p.Role.DefaultModel != "anthropic/claude-sonnet-5-5" {
			t.Errorf("parsed = %+v", p)
		}
	})
	t.Run("a model the platform does not serve", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "claude-opus-5-5", "claude-haiku-5-5", 1)})
		if res.OK || !strings.Contains(problemAt(res, ".factory/roles/coder.yaml"), "anthropic/claude-haiku-5-5 is not served") {
			t.Fatalf("result = %+v", res)
		}
		// The workflows that run the role fail the same way a run would.
		if !strings.Contains(problemAt(res, ".factory/workflows/fast.yaml"), "role coder default model anthropic/claude-haiku-5-5 is not served") {
			t.Errorf("problems = %+v", res.Problems)
		}
	})
	t.Run("a harness that cannot use the model", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "default_model: anthropic/claude-opus-5-5", "default_harness: claude-code\ndefault_model: openrouter/openai/gpt-5.6-luna", 1)})
		if res.OK || !strings.Contains(problemAt(res, ".factory/roles/coder.yaml"), "default_harness claude-code cannot use") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("a role harness that works", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "default_model: anthropic/claude-opus-5-5", "default_harness: opencode\ndefault_model: openrouter/openai/gpt-5.6-luna\ndefault_budget_usd: 12", 1)})
		if !res.OK {
			t.Fatalf("problems = %+v", res.Problems)
		}
	})
	t.Run("a role that breaks the built-in workflow using it", func(t *testing.T) {
		// code-reviewer without its verdict contract no longer fits the
		// agent-verdict group of default-build.
		res := validate(t, projectFiles(), File{Path: ".factory/roles/code-reviewer.yaml", Content: "name: code-reviewer\nversion: 2\nsystem_prompt_file: prompts/code-reviewer.md\n"},
			File{Path: ".factory/roles/prompts/code-reviewer.md", Content: "Review it.\n"})
		if res.OK || !strings.Contains(problemAt(res, ".factory/workflows/default-build.yaml"), "does not return a review verdict") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("a prompt change checks the role that reads it", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/roles/prompts/coder.md", Content: "  \n"})
		if res.OK {
			t.Fatalf("an empty prompt passed: %+v", res)
		}
		if res := validate(t, projectFiles(), File{Path: ".factory/roles/prompts/coder.md", Content: "Write Go.\n"}); !res.OK {
			t.Errorf("a new prompt: %+v", res.Problems)
		}
	})
	t.Run("a workflow the interpreter cannot run", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/ship.yaml", Content: "name: ship\nversion: 1\nsteps:\n  - id: ship\n    action: release.create\n"})
		if res.OK || problemAt(res, ".factory/workflows/ship.yaml") == "" {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("a workflow with a model nobody serves", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/fast.yaml", Content: strings.Replace(fastWorkflow, "role: coder", "role: coder, model: anthropic/claude-haiku-5-5", 1)})
		if res.OK || !strings.Contains(problemAt(res, ".factory/workflows/fast.yaml"), "is not served by this platform") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("M20 a gate that selects suites finds them in the project's checks", func(t *testing.T) {
		suited := strings.Replace(fastWorkflow, "gate: {type: command}", "gate: {type: command, suites: {names: [unit]}}", 1)
		files := projectFiles()
		files[".factory/config.yaml"] = "workflows: {bug: fast}\nchecks:\n  unit: {run: go test ./...}\n"
		if res := validate(t, files, File{Path: ".factory/workflows/fast.yaml", Content: suited}); !res.OK {
			t.Errorf("a suite the project declares: %+v", res.Problems)
		}
		files[".factory/config.yaml"] = "workflows: {bug: fast}\nchecks:\n  lint: {run: golangci-lint run}\n"
		res := validate(t, files, File{Path: ".factory/workflows/fast.yaml", Content: suited})
		if msg := problemAt(res, ".factory/workflows/fast.yaml"); res.OK || !strings.Contains(msg, "unit") {
			t.Errorf("a suite the project lacks: %+v", res)
		}
		// Without a config.yaml the implicit lint and test are there.
		delete(files, ".factory/config.yaml")
		byPhase := strings.Replace(fastWorkflow, "gate: {type: command}", "gate: {type: command, suites: {phase: run}}", 1)
		if res := validate(t, files, File{Path: ".factory/workflows/fast.yaml", Content: byPhase}); !res.OK {
			t.Errorf("the implicit suites: %+v", res.Problems)
		}
	})
	t.Run("a workflow named differently from its file", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/other.yaml", Content: fastWorkflow})
		if res.OK || !strings.Contains(problemAt(res, ".factory/workflows/other.yaml"), `is named "fast"`) {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("a syntax error", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/fast.yaml", Content: "name: fast\nsteps: [\n"})
		if res.OK || problemAt(res, ".factory/workflows/fast.yaml") == "" {
			t.Fatalf("result = %+v", res)
		}
		if _, ok := res.Parsed[".factory/workflows/fast.yaml"]; ok {
			t.Error("a workflow that does not parse has a parsed form")
		}
	})
	t.Run("a workflow that parses is drawn even when it does not pass", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/fast.yaml", Content: strings.Replace(fastWorkflow, "role: coder", "role: ghost", 1)})
		if res.OK {
			t.Fatal("a missing role passed")
		}
		if p := res.Parsed[".factory/workflows/fast.yaml"]; p.Workflow == nil || len(p.Workflow.Steps) != 2 {
			t.Errorf("parsed = %+v", p)
		}
	})
	t.Run("removing a repo workflow and a repo role", func(t *testing.T) {
		files := projectFiles()
		files[".factory/workflows/default-build.yaml"] = strings.Replace(fastWorkflow, "fast", "default-build", 1)
		res := validate(t, files, File{Path: ".factory/workflows/default-build.yaml", Delete: true})
		if !res.OK || len(res.Changes) != 1 || res.Changes[0].Action != "delete" {
			t.Errorf("deleting an override: %+v", res)
		}
		// fast still runs the repo's coder, which deleting reverts to the built-in.
		res = validate(t, files, File{Path: ".factory/roles/coder.yaml", Delete: true}, File{Path: ".factory/roles/prompts/coder.md", Delete: true})
		if !res.OK {
			t.Errorf("deleting the coder override: %+v", res.Problems)
		}
	})
	t.Run("removing a workflow the project still names is refused", func(t *testing.T) {
		// config.yaml sends bug issues to fast, which exists only in the repo.
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/fast.yaml", Delete: true})
		msg := problemAt(res, ".factory/workflows/fast.yaml")
		if res.OK || !strings.Contains(msg, "cannot be removed") || !strings.Contains(msg, "bug issues") {
			t.Fatalf("result = %+v", res)
		}
		// Once the project names another, it can go.
		files := projectFiles()
		files[".factory/config.yaml"] = "workflows: {bug: bug-fix}\n"
		if res := validate(t, files, File{Path: ".factory/workflows/fast.yaml", Delete: true}); !res.OK {
			t.Errorf("an unused workflow: %+v", res.Problems)
		}
		// The project's default workflow, named for all issues, is as much in use.
		files[".factory/config.yaml"] = "workflow: fast\n"
		if res := validate(t, files, File{Path: ".factory/workflows/fast.yaml", Delete: true}); res.OK || !strings.Contains(problemAt(res, ".factory/workflows/fast.yaml"), "issues still runs it") {
			t.Errorf("the default workflow: %+v", res)
		}
	})
	t.Run("removing a role a workflow still runs is refused", func(t *testing.T) {
		files := projectFiles()
		files[".factory/roles/scribe.yaml"] = "name: scribe\nversion: 1\nsystem_prompt_file: prompts/scribe.md\n"
		files[".factory/roles/prompts/scribe.md"] = "Write docs.\n"
		files[".factory/workflows/docs.yaml"] = "name: docs\nversion: 1\nsteps:\n  - id: write\n    agent: {role: scribe}\n"
		res := validate(t, files, File{Path: ".factory/roles/scribe.yaml", Delete: true}, File{Path: ".factory/roles/prompts/scribe.md", Delete: true})
		if res.OK || problemAt(res, ".factory/workflows/docs.yaml") == "" {
			t.Fatalf("result = %+v", res)
		}
		// Nothing runs it once the workflow goes too.
		res = validate(t, files, File{Path: ".factory/roles/scribe.yaml", Delete: true}, File{Path: ".factory/roles/prompts/scribe.md", Delete: true}, File{Path: ".factory/workflows/docs.yaml", Delete: true})
		if !res.OK {
			t.Errorf("removing both: %+v", res.Problems)
		}
	})
	t.Run("a file that already reads as proposed is no change", func(t *testing.T) {
		res := validate(t, projectFiles(), File{Path: ".factory/workflows/fast.yaml", Content: fastWorkflow}, File{Path: ".factory/workflows/gone.yaml", Delete: true})
		if !res.OK || len(res.Changes) != 0 {
			t.Errorf("result = %+v", res)
		}
	})
}

func TestValidateRefusesWhatTheEditorDoesNotWrite(t *testing.T) {
	tests := []struct {
		name string
		file File
		want string
	}{
		{"the project's config", File{Path: ".factory/config.yaml", Content: "workflow: x\n"}, "writes workflows"},
		{"the protected paths list", File{Path: ".factory/protected-paths.yaml", Content: "paths: []\n"}, "writes workflows"},
		{"outside .factory", File{Path: "mise.toml", Content: "x"}, "writes workflows"},
		{"a nested workflow", File{Path: ".factory/workflows/sub/x.yaml", Content: "x"}, "writes workflows"},
		{"a bad name", File{Path: ".factory/workflows/Bad_Name.yaml", Content: "x"}, "writes workflows"},
		{"a path that leaves the directory", File{Path: ".factory/roles/../../mise.toml", Content: "x"}, "clean path"},
		{"an absolute path", File{Path: "/.factory/roles/x.yaml", Content: "x"}, "clean path"},
		{"empty content", File{Path: ".factory/workflows/x.yaml", Content: " \n"}, "is empty"},
		{"content on a delete", File{Path: ".factory/workflows/x.yaml", Content: "x", Delete: true}, "no content"},
		{"a huge file", File{Path: ".factory/workflows/x.yaml", Content: strings.Repeat("x", maxFileBytes+1)}, "larger than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := validate(t, projectFiles(), tt.file)
			if res.OK || len(res.Problems) == 0 || !strings.Contains(res.Problems[0].Message, tt.want) {
				t.Fatalf("result = %+v, want %q", res, tt.want)
			}
		})
	}
	t.Run("no files, a file twice, too many files", func(t *testing.T) {
		if res := validate(t, projectFiles()); res.OK {
			t.Error("an empty change passed")
		}
		f := File{Path: ".factory/workflows/fast.yaml", Content: fastWorkflow}
		if res := validate(t, projectFiles(), f, f); res.OK || !strings.Contains(res.Problems[0].Message, "twice") {
			t.Errorf("a file twice: %+v", res)
		}
		var many []File
		for i := range maxFiles + 1 {
			many = append(many, File{Path: ".factory/workflows/w" + string(rune('a'+i)) + ".yaml", Content: "x"})
		}
		if res := validate(t, projectFiles(), many...); res.OK || !strings.Contains(res.Problems[0].Message, "at most") {
			t.Errorf("too many: %+v", res)
		}
	})
}

// D166, D169: the models are read at each validation, so a provider added in
// the UI validates at once; a failing read fails the validation.
func TestValidateReadsModelsEachTime(t *testing.T) {
	haiku := File{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "claude-opus-5-5", "claude-haiku-5-5", 1)}
	current := served
	var readErr error
	e := newEditor(newRepo(projectFiles()), &fakeIssues{})
	e.Models = func(context.Context) (Models, error) { return current, readErr }

	if res, err := e.Validate(t.Context(), target, []File{haiku}); err != nil || res.OK {
		t.Fatalf("before the provider: %+v, %v", res, err)
	}
	current = Models{Default: served.Default, Providers: config.Providers{{Name: "anthropic", Kind: "anthropic", Models: []string{"claude-sonnet-5-5", "claude-haiku-5-5"}}}}
	if res, err := e.Validate(t.Context(), target, []File{haiku}); err != nil || !res.OK {
		t.Fatalf("after the provider is added: %+v, %v", res, err)
	}
	readErr = errors.New("database down")
	if _, err := e.Validate(t.Context(), target, []File{haiku}); !errors.Is(err, readErr) {
		t.Errorf("err = %v", err)
	}
}

func TestValidateWithoutKnownModels(t *testing.T) {
	e := newEditor(newRepo(projectFiles()), &fakeIssues{})
	e.Models = nil
	res, err := e.Validate(t.Context(), target, []File{{Path: ".factory/roles/coder.yaml", Content: strings.Replace(coderRole, "claude-opus-5-5", "claude-haiku-5-5", 1)}})
	if err != nil || !res.OK {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "models are not checked") }) {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

// A workflow the change does not write that fails without the change is not
// the change's doing: it is a warning, and the change goes ahead.
func TestValidateSeparatesWhatAlreadyFailed(t *testing.T) {
	files := projectFiles()
	files[".factory/workflows/old.yaml"] = "name: old\nversion: 1\nsteps:\n  - id: a\n    agent: {role: coder, model: anthropic/claude-haiku-5-5}\n"
	res := validate(t, files, modelChange("anthropic/claude-sonnet-5-5"))
	if !res.OK {
		t.Fatalf("a change held for what was already broken: %+v", res.Problems)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.Contains(w, ".factory/workflows/old.yaml already fails without this change")
	}) {
		t.Errorf("warnings = %v", res.Warnings)
	}
	// Writing the broken workflow is the change's doing.
	res = validate(t, files, File{Path: ".factory/workflows/old.yaml", Content: files[".factory/workflows/old.yaml"] + "  - id: b\n    gate: {type: command}\n"})
	if res.OK {
		t.Error("a broken workflow the change writes passed")
	}
}
