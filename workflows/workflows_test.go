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

// M3 acceptance: feature loops from the reviewer back to implement.
func TestFeatureShape(t *testing.T) {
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
			t.Errorf("step %q is a preview gate; feature has none since version 4", st.ID)
		}
	}
	if w.Version != 5 {
		t.Errorf("version = %d, want 5", w.Version)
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
	if g := byID["shows-bug"].Gate; g.Suites == nil || !slices.Equal(g.Suites.Tags, []string{"test"}) || len(g.Run) != 0 || w.Version != 3 {
		t.Errorf("shows-bug selects %+v (workflow version %d), want suites tagged test in version 3", g.Suites, w.Version)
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
// feature with the flag-cleanup role as the coder.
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
	// M20.1 (D265): flag-cleanup mirrors feature, preview gate dropped in
	// version 3 as feature dropped it in version 4.
	if fc.Version != 3 {
		t.Errorf("flag-cleanup version = %d, want 3", fc.Version)
	}
	if len(fc.Steps) != len(def.Steps) {
		t.Fatalf("flag-cleanup has %d steps, feature %d", len(fc.Steps), len(def.Steps))
	}
	for i, s := range fc.Steps {
		if d := def.Steps[i]; s.ID != d.ID || s.Kind() != d.Kind() {
			t.Errorf("step %d is %s (%v), feature has %s (%v)", i, s.ID, s.Kind(), d.ID, d.Kind())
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
	for _, name := range []string{"feature", "build-e2e", "config-change", "flag-cleanup", "bug-fix", "verify-map", "verify-maintain"} {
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

// M21 (D269): default-build is feature's old name.
func TestAliasesResolveToTheirWorkflow(t *testing.T) {
	if Default != "feature" || Canonical("default-build") != "feature" || Canonical("bug-fix") != "bug-fix" || Canonical("nope") != "nope" {
		t.Errorf("Default %q, Canonical(default-build) %q", Default, Canonical("default-build"))
	}
	old, err := Get("default-build")
	if err != nil {
		t.Fatal(err)
	}
	if now, _ := Get("feature"); old.Name != "feature" || old.Version != now.Version {
		t.Errorf("Get(default-build) = %s@%d, want feature@%d", old.Name, old.Version, now.Version)
	}
	if _, err := Raw("default-build"); err != nil {
		t.Errorf("Raw(default-build): %v", err)
	}
	for alias, to := range Aliases {
		if _, err := Get(to); err != nil {
			t.Errorf("alias %s names %s, which does not exist: %v", alias, to, err)
		}
		if slices.Contains(Names(), alias) {
			t.Errorf("alias %s is also a built-in file", alias)
		}
	}
}

// M21 (D269, D271, D272, D274): feature, bug-fix, refactor, investigate, perf and delegate
// are selectable, with the description triage reads; the others are not.
func TestSelectableBuiltIns(t *testing.T) {
	for _, name := range Names() {
		w, err := Get(name)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Contains([]string{"feature", "bug-fix", "refactor", "investigate", "perf", "delegate"}, name)
		if w.Selectable != want {
			t.Errorf("%s selectable = %v, want %v", name, w.Selectable, want)
		}
		if w.Selectable && w.Description == "" {
			t.Errorf("%s is selectable without a description", name)
		}
	}
}

// M21 (D274): delegate is a read-only lead step returning the breakdown, then
// the action that proposes it; nothing opens a change request.
func TestDelegateShape(t *testing.T) {
	w, err := Get("delegate")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Steps) != 2 || w.Steps[0].Agent == nil || w.Steps[0].Agent.RoleName() != "planner" || w.Steps[1].Action != config.ActionPlanPropose {
		t.Fatalf("steps = %+v", w.Steps)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	if rs["planner"].OutputContract != config.ContractIssueBreakdown {
		t.Errorf("planner contract = %q", rs["planner"].OutputContract)
	}
}

// M21 (D269): the label that picks a workflow.
func TestFromLabels(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   string
	}{
		{nil, ""},
		{[]string{"factory", "task"}, ""},
		{[]string{"workflow:refactor"}, "refactor"},
		{[]string{"Workflow:Refactor"}, "refactor"},
		{[]string{"bug", "workflow:bug-fix", "workflow:other"}, "bug-fix"},
		{[]string{"workflow:"}, ""},
		{[]string{"workflows:x"}, ""},
	} {
		if got := FromLabels(tc.labels); got != tc.want {
			t.Errorf("FromLabels(%v) = %q, want %q", tc.labels, got, tc.want)
		}
	}
}

// M21 (D271): investigate answers on the issue and opens no change request; its
// only agent step reads and returns a report, and the run ends with the comment.
func TestInvestigateShape(t *testing.T) {
	w, err := Get("investigate")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Steps) != 2 || w.Steps[0].Agent == nil || w.Steps[0].Agent.RoleName() != "investigator" || w.Steps[1].Action != config.ActionIssueComment {
		t.Fatalf("steps = %+v", w.Steps)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil || rs["investigator"].OutputContract != config.ContractInvestigationReport {
		t.Fatalf("roles = %+v, %v", rs, err)
	}
	for _, s := range w.Steps {
		if s.Action == config.ActionOpenChangeRequest || s.Action == config.ActionEnqueue || s.Gate != nil {
			t.Errorf("step %s opens or merges a change, or gates one", s.ID)
		}
	}
}

// M21 (D271): refactor is feature's shape with a coder told to keep behavior,
// and a tests-unchanged gate after the command gates that goes back to it.
func TestRefactorShape(t *testing.T) {
	w, err := Get("refactor")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range w.Steps {
		ids = append(ids, s.ID)
	}
	if want := []string{"implement", "checks", "tests-unchanged", "review", "open-change-request", "merge"}; !slices.Equal(ids, want) {
		t.Fatalf("steps = %v, want %v", ids, want)
	}
	g := w.Steps[2].Gate
	if g == nil || g.Type != domain.GateTestsUnchanged || g.OnFail == nil || g.OnFail.Goto != "implement" || g.Policy != domain.GateBlocking {
		t.Errorf("tests-unchanged gate = %+v", g)
	}
	if w.Steps[0].Agent.RoleName() != "refactorer" {
		t.Errorf("implement runs %s", w.Steps[0].Agent.RoleName())
	}
	r, err := roles.Get("refactorer")
	if err != nil || !strings.Contains(r.SystemPrompt, "Keep behavior exactly as it is") {
		t.Errorf("refactorer = %v, %v", r.SystemPrompt, err)
	}
}

// M21 (D272): perf measures its change against the base before review.
func TestPerfWorkflowM21(t *testing.T) {
	w, err := Get("perf")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range w.Steps {
		ids = append(ids, s.ID)
	}
	want := []string{"implement", "checks", "benchmark", "review", "open-change-request", "merge"}
	if !slices.Equal(ids, want) {
		t.Fatalf("steps = %v, want %v", ids, want)
	}
	g := w.Steps[2].Gate
	if g.Type != domain.GateBenchmark || g.Suite != "bench" || g.Runs != 6 || g.Better != domain.BetterLower || g.MinGain != 2 ||
		g.OnFail == nil || g.OnFail.Goto != "implement" {
		t.Errorf("benchmark gate = %+v", g)
	}
	rs, err := config.ResolveRoles(w, roles.Get)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rs["perf-coder"].SystemPrompt, "Measure first") {
		t.Errorf("the perf coder's prompt does not say to measure first:\n%s", rs["perf-coder"].SystemPrompt)
	}
	// It needs the project's bench suite; without one the run says so.
	if err := w.CheckSuites([]config.Suite{{Name: "lint", Run: []string{"x"}}}); err == nil || !strings.Contains(err.Error(), `"bench"`) {
		t.Errorf("CheckSuites without a bench suite = %v", err)
	}
	if err := w.CheckSuites([]config.Suite{{Name: "lint", Run: []string{"x"}}, {Name: "bench", Run: []string{"y"}}}); err != nil {
		t.Errorf("CheckSuites with a bench suite = %v", err)
	}
}
