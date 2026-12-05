package workflows

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/roles"
)

func TestEveryBuiltInIsValid(t *testing.T) {
	names := Names()
	if !slices.Contains(names, Default) {
		t.Fatalf("Names() = %v, missing %q", names, Default)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			w, err := Get(name)
			if err != nil {
				t.Fatal(err)
			}
			// Built-in workflows run with built-in roles only.
			if _, err := config.ResolveRoles(w, roles.Get); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// M3 acceptance: default-build loops from the reviewer back to implement.
func TestDefaultBuildShape(t *testing.T) {
	w, err := Get(Default)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []config.StepKind
	for _, s := range w.Steps {
		kinds = append(kinds, s.Kind())
	}
	want := []config.StepKind{config.StepAgent, config.StepGate, config.StepParallel, config.StepAction, config.StepAction}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	// M6 (D88): the change request is opened, then merged by the queue.
	if w.Steps[3].Action != config.ActionOpenChangeRequest || w.Steps[4].Action != config.ActionEnqueue {
		t.Errorf("actions = %q, %q", w.Steps[3].Action, w.Steps[4].Action)
	}
	// M20.1 (D265): no preview gate; a preview is an environment, not a step.
	for _, st := range w.Steps {
		if st.Gate != nil && st.Gate.Type == domain.GatePreview {
			t.Errorf("step %q is a preview gate; default-build has none since version 4", st.ID)
		}
	}
	if w.Version != 4 {
		t.Errorf("version = %d, want 4", w.Version)
	}
	// D89: what the queue sends back goes to the coder.
	if o := w.Steps[4].OnFail; o == nil || o.Action != config.OnFailGoto || o.Goto != "implement" || o.MaxLoops != 2 {
		t.Errorf("merge onFail = %+v", o)
	}
	for _, i := range []int{1, 2} {
		if o := w.Steps[i].Gate.OnFail; o.Action != config.OnFailGoto || o.Goto != "implement" {
			t.Errorf("steps[%d] onFail = %+v, want goto implement", i, o)
		}
	}
}

// M20.1 (D265): build-e2e drops the preview gate in version 5.
func TestBuildE2EHasNoPreviewGate(t *testing.T) {
	w, err := Get("build-e2e")
	if err != nil {
		t.Fatal(err)
	}
	if w.Version != 5 {
		t.Errorf("version = %d, want 5", w.Version)
	}
	for _, st := range w.Steps {
		if st.Gate != nil && st.Gate.Type == domain.GatePreview {
			t.Errorf("step %q is a preview gate", st.ID)
		}
	}
}

func TestGetUnknown(t *testing.T) {
	if _, err := Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// M6 (D96): bugs run bug-fix unless their project names another workflow.
func TestBugFixIsTheDefaultForBugs(t *testing.T) {
	if DefaultFor("bug") != "bug-fix" || DefaultFor("task") != Default || DefaultFor("") != Default {
		t.Errorf("defaults: bug %q, task %q, none %q", DefaultFor("bug"), DefaultFor("task"), DefaultFor(""))
	}
	w, err := Get("bug-fix")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range w.Steps {
		ids = append(ids, s.ID)
	}
	want := []string{"investigate", "decide", "reproduce", "shows-bug", "fix", "keeps-test", "checks", "review", "open-change-request", "merge"}
	if !slices.Equal(ids, want) {
		t.Fatalf("steps = %v", ids)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	if rs["bug-investigator"].OutputContract != config.ContractBugFindings || rs["bug-reviewer"].OutputContract != config.ContractReviewVerdict {
		t.Errorf("roles = %+v", rs)
	}
	byID := map[string]config.Step{}
	for _, s := range w.Steps {
		byID[s.ID] = s
	}
	for id, testable := range map[string]bool{"decide": false, "reproduce": true, "shows-bug": true, "keeps-test": true} {
		if c := byID[id].When; c == nil || c.Step != "investigate" || c.Field != "testable" || c.Equals != testable {
			t.Errorf("%s runs when %+v, want testable=%v", id, c, testable)
		}
	}
	for _, id := range []string{"investigate", "fix", "checks", "review", "merge"} {
		if byID[id].When != nil {
			t.Errorf("%s is conditional", id)
		}
	}
	if g := byID["shows-bug"].Gate; g.Expect != config.ExpectFail || g.OnFail.Goto != "reproduce" {
		t.Errorf("shows-bug = %+v", g)
	}
	// M20 (D244): the test that shows the bug runs the suites tagged test, and
	// the checks after the fix those of the run phase.
	if g := byID["shows-bug"].Gate; g.Suites == nil || !slices.Equal(g.Suites.Tags, []string{"test"}) || len(g.Run) != 0 || w.Version != 2 {
		t.Errorf("shows-bug selects %+v (workflow version %d), want suites tagged test in version 2", g.Suites, w.Version)
	}
	if g := byID["checks"].Gate; g.Suites == nil || g.Suites.Phase != config.PhaseRun || len(g.Run) != 0 {
		t.Errorf("checks = %+v, want the suites of the run phase", g)
	}
	if g := byID["keeps-test"].Gate; g.Step != "reproduce" || g.OnFail.Goto != "fix" {
		t.Errorf("keeps-test = %+v", g)
	}
	if g := byID["decide"].Gate; g.SendBack == nil || g.SendBack.Goto != "investigate" {
		t.Errorf("decide = %+v", g)
	}
	if o := byID["merge"].OnFail; o == nil || o.Goto != "fix" {
		t.Errorf("merge onFail = %+v", o)
	}
}

// M13 (D163): an issue labelled flag-cleanup runs flag-cleanup, which is
// default-build with the flag-cleanup role as the coder.
func TestFlagCleanupWorkflow(t *testing.T) {
	if ForLabels(nil) != "" || ForLabels([]string{"bug", "task"}) != "" {
		t.Error("labels that name no built-in workflow selected one")
	}
	if got := ForLabels([]string{"factory", "task", "no-flag", domain.LabelFlagCleanup}); got != "flag-cleanup" {
		t.Errorf("ForLabels = %q, want flag-cleanup", got)
	}
	fc, err := Get("flag-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	def, err := Get(Default)
	if err != nil {
		t.Fatal(err)
	}
	// M20.1 (D265): default-build no longer has the preview gate that
	// flag-cleanup still carries.
	var fcSteps []config.Step
	for _, s := range fc.Steps {
		if s.Gate == nil || s.Gate.Type != domain.GatePreview {
			fcSteps = append(fcSteps, s)
		}
	}
	if len(fcSteps) != len(def.Steps) {
		t.Fatalf("flag-cleanup has %d steps besides the preview gate, default-build %d", len(fcSteps), len(def.Steps))
	}
	for i, s := range fcSteps {
		if d := def.Steps[i]; s.ID != d.ID || s.Kind() != d.Kind() {
			t.Errorf("step %d is %s (%v), default-build has %s (%v)", i, s.ID, s.Kind(), d.ID, d.Kind())
		}
	}
	if fc.Steps[0].Agent == nil || fc.Steps[0].Agent.Role != "flag-cleanup" {
		t.Errorf("implement = %+v, want the flag-cleanup role", fc.Steps[0])
	}
}

// M14 (D169): an issue labelled config-change runs the built-in config-change
// workflow, which adopts the branch the control plane wrote and has no agent.
func TestConfigChange(t *testing.T) {
	if got := ForLabels([]string{"factory", "task", domain.LabelNoFlag, domain.LabelConfigChange}); got != "config-change" {
		t.Errorf("ForLabels = %q", got)
	}
	w, err := Get("config-change")
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, s := range w.Steps {
		if s.Kind() == config.StepAgent || s.Kind() == config.StepParallel {
			t.Errorf("step %s: a config change runs no agent", s.ID)
		}
		steps = append(steps, s.ID)
	}
	if want := []string{"adopt", "checks", "open-change-request", "merge"}; !slices.Equal(steps, want) {
		t.Errorf("steps = %v, want %v", steps, want)
	}
	if w.Steps[0].Action != config.ActionAdoptBranch || w.Steps[1].Gate.Type != domain.GateCommand || w.Steps[3].Action != config.ActionEnqueue {
		t.Errorf("steps = %+v", w.Steps)
	}
	raw, err := Raw("config-change")
	if err != nil || len(raw) == 0 {
		t.Fatalf("Raw = %d bytes, %v", len(raw), err)
	}
	if _, err := Raw("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Raw(nope) = %v", err)
	}
}

// M20 (D243): the built-in workflows that check a change with the project's
// checks select its suites of the run phase instead of listing lint and test
// (bug-fix too, D244, see TestBugFixIsTheDefaultForBugs).
func TestBuiltInChecksSelectSuites(t *testing.T) {
	for _, name := range []string{"default-build", "build-e2e", "config-change", "flag-cleanup", "bug-fix", "verify-map", "verify-maintain"} {
		t.Run(name, func(t *testing.T) {
			w, err := Get(name)
			if err != nil {
				t.Fatal(err)
			}
			var checks *config.Gate
			for _, s := range w.Steps {
				if s.ID == "checks" {
					checks = s.Gate
				}
			}
			if checks == nil || checks.Type != domain.GateCommand || checks.Suites == nil || checks.Suites.Phase != config.PhaseRun || len(checks.Run) != 0 {
				t.Errorf("checks gate = %+v, want suites of the run phase and no commands", checks)
			}
		})
	}
	e2e, _ := Get("build-e2e")
	for _, s := range e2e.Steps {
		if s.ID == "e2e" && (s.Gate.Suites != nil || !slices.Equal(s.Gate.Run, []string{"mise run e2e:local"}) || s.Gate.Repos != config.GateReposPrimary) {
			t.Errorf("build-e2e's e2e gate = %+v, want the raw command in the primary", s.Gate)
		}
	}
}

// M20 (D251): issues labelled verify-map and verify-maintain run the built-in
// workflows that write and keep the feature map: the mapper, the project's
// checks, a proof run of the map, a review, the change request and the queue.
func TestVerifyMapWorkflows(t *testing.T) {
	for label, name := range map[string]string{domain.LabelVerifyMap: "verify-map", domain.LabelVerifyMaintain: "verify-maintain"} {
		if got := ForLabels([]string{"factory", "task", domain.LabelNoFlag, label}); got != name {
			t.Errorf("ForLabels(%s) = %q, want %s", label, got, name)
		}
		w, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		byID := map[string]config.Step{}
		for _, s := range w.Steps {
			ids = append(ids, s.ID)
			byID[s.ID] = s
		}
		if got := strings.Join(ids, " "); got != "implement checks prove review open-change-request merge" {
			t.Errorf("%s steps = %s", name, got)
		}
		if a := byID["implement"].Agent; a == nil || a.Role != "verify-mapper" {
			t.Errorf("%s implement = %+v, want the verify-mapper", name, byID["implement"])
		}
		if p := byID["prove"]; p.Action != config.ActionVerifyProve || p.OnFail == nil || p.OnFail.Goto != "implement" || p.OnFail.MaxLoops != 2 {
			t.Errorf("%s prove = %+v, want verify.prove looping back to implement twice", name, p)
		}
		if byID["merge"].Action != config.ActionEnqueue {
			t.Errorf("%s merge = %+v", name, byID["merge"])
		}
	}
}
