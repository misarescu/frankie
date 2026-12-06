package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

const checksExample = `
services:
  - postgres:17
  - redis:7
checks:
  backend:unit:
    run: go test ./...
    paths: ["**/*.go", go.mod, go.sum, "db/**"]
    services: [postgres]
    tags: [test, backend]
    timeout: 20m
  frontend:
    run: [bun install, bun test]
    paths: ["frontend/**"]
    services: []
    tags: [test, frontend]
  api:e2e:
    run: bru run --env staging
    phases: []
    tags: [e2e]
    results: junit.xml
`

func suiteNames(ss []Suite) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.Name
	}
	return out
}

func TestParseChecksM20(t *testing.T) {
	p, err := ParseProject([]byte(checksExample), 5)
	if err != nil {
		t.Fatal(err)
	}
	suites := p.Suites()
	if got, want := suiteNames(suites), []string{"api:e2e", "backend:unit", "frontend"}; !slices.Equal(got, want) {
		t.Fatalf("suites = %v, want %v (sorted, explicit only)", got, want)
	}
	unit, _ := SuiteByName(suites, "backend:unit")
	if !slices.Equal(unit.Run, []string{"go test ./..."}) || unit.Timeout != Duration(20*time.Minute) || !slices.Equal(unit.Services, []string{"postgres"}) {
		t.Errorf("backend:unit = %+v", unit)
	}
	if !slices.Equal(unit.Phases, []string{PhaseRun, PhaseQueue}) {
		t.Errorf("phases default = %v", unit.Phases)
	}
	front, _ := SuiteByName(suites, "frontend")
	if !slices.Equal(front.Run, []string{"bun install", "bun test"}) || front.Services == nil || len(front.Services) != 0 {
		t.Errorf("frontend = %+v: services [] means none", front)
	}
	if unit.Services == nil || len(unit.Services) != 1 {
		t.Errorf("services = %v", unit.Services)
	}
	e2e, _ := SuiteByName(suites, "api:e2e")
	if e2e.Phases == nil || len(e2e.Phases) != 0 || e2e.Services != nil || e2e.ResultsPath() != "junit.xml" {
		t.Errorf("api:e2e = %+v: phases [] is only when named, services omitted is all", e2e)
	}
}

func TestSuitesImplicitDefaultsM20(t *testing.T) {
	p, err := ParseProject([]byte("workflow: default-build\n"), 5)
	if err != nil {
		t.Fatal(err)
	}
	suites := p.Suites()
	if got := suiteNames(suites); !slices.Equal(got, []string{"lint", "test"}) {
		t.Fatalf("suites = %v", got)
	}
	if suites[0].Run[0] != "mise run lint" || suites[1].Run[0] != "mise run test" || !suites[0].HasTag("lint") || !suites[1].HasTag("test") {
		t.Errorf("suites = %+v", suites)
	}
	for _, s := range suites {
		if !s.InPhase(PhaseRun) || !s.InPhase(PhaseQueue) || len(s.Paths) != 0 || !MatchPaths(s, nil) {
			t.Errorf("%s: must run in both phases and always: %+v", s.Name, s)
		}
	}
	// Mutating a returned list does not change the project's.
	suites[0].Run[0] = "x"
	if p.Suites()[0].Run[0] != "mise run lint" {
		t.Error("Suites shares its commands between calls")
	}
}

func TestSuitesE2EAliasM20(t *testing.T) {
	p, err := ParseProject([]byte("e2e: {command: bru run, results: out/junit.xml}\n"), 5)
	if err != nil {
		t.Fatal(err)
	}
	suites := p.Suites()
	if got := suiteNames(suites); !slices.Equal(got, []string{"e2e", "lint", "test"}) {
		t.Fatalf("suites = %v", got)
	}
	e2e, _ := SuiteByName(suites, SuiteE2E)
	if e2e.Run[0] != "bru run" || e2e.Results != "out/junit.xml" || e2e.InPhase(PhaseRun) || e2e.InPhase(PhaseQueue) || !e2e.HasTag("e2e") {
		t.Errorf("e2e = %+v", e2e)
	}
	// Nothing selects it by phase, so today's gates do not run it.
	if sel, _ := SelectSuites(suites, SuiteSelector{Phase: PhaseRun}); slices.Contains(suiteNames(sel), "e2e") {
		t.Error("the e2e alias runs in the run phase")
	}

	t.Run("an explicit e2e suite wins", func(t *testing.T) {
		p, err := ParseProject([]byte("e2e: {command: bru run}\nchecks:\n  e2e: {run: make e2e, phases: []}\n"), 5)
		if err != nil {
			t.Fatal(err)
		}
		suites := p.Suites()
		if got := suiteNames(suites); !slices.Equal(got, []string{"e2e"}) || suites[0].Run[0] != "make e2e" {
			t.Errorf("suites = %+v", suites)
		}
	})
}

func TestParseChecksInvalidM20(t *testing.T) {
	const pg = "services: [postgres:17]\n"
	tests := []struct {
		name, yaml, want string
	}{
		{"bad name", "checks:\n  Bad Name: {run: x}\n", "not a suite name"},
		{"empty name start", "checks:\n  ':x': {run: x}\n", "not a suite name"},
		{"no run", "checks:\n  a: {paths: [x]}\n", "a.run: at least one command"},
		{"empty command", "checks:\n  a: {run: ['  ']}\n", "a.run[0]: is empty"},
		{"too many commands", "checks:\n  a: {run: [1,2,3,4,5,6,7,8,9,10,11]}\n", "at most 10"},
		{"run is a number", "checks:\n  a: {run: 4}\n", "command or a list"},
		{"unknown key", "checks:\n  a: {run: x, path: [y]}\n", "unknown field"},
		{"a name key that is not the key", "checks:\n  a: {name: b, run: x}\n", "is not the key"},
		{"bad glob", "checks:\n  a: {run: x, paths: ['a/**b']}\n", "** must be a whole segment"},
		{"absolute glob", "checks:\n  a: {run: x, paths: ['/a']}\n", "relative"},
		{"empty glob", "checks:\n  a: {run: x, paths: ['']}\n", "empty pattern"},
		{"unknown service", pg + "checks:\n  a: {run: x, services: [redis]}\n", `"redis" is not one of the project's services`},
		{"duplicate service", pg + "checks:\n  a: {run: x, services: [postgres, postgres]}\n", "listed twice"},
		{"bad phase", "checks:\n  a: {run: x, phases: [merge]}\n", `"merge" must be run or queue`},
		{"duplicate phase", "checks:\n  a: {run: x, phases: [run, run]}\n", "listed twice"},
		{"bad tag", "checks:\n  a: {run: x, tags: ['Up Per']}\n", "tags"},
		{"timeout too short", "checks:\n  a: {run: x, timeout: 1s}\n", "must be between"},
		{"timeout too long", "checks:\n  a: {run: x, timeout: 3h}\n", "must be between"},
		{"timeout not a duration", "checks:\n  a: {run: x, timeout: soon}\n", "invalid duration"},
		{"results outside the repo", "checks:\n  a: {run: x, results: ../x.xml}\n", "clean path inside the repository"},
		{"absolute results", "checks:\n  a: {run: x, results: /x.xml}\n", "clean path inside the repository"},
		{"repo without owner", "checks:\n  a: {run: x, repos: [name]}\n", "owner/name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseProject([]byte(tt.yaml), 5)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
	t.Run("too many suites", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("checks:\n")
		for i := range MaxSuites + 1 {
			b.WriteString("  s" + strings.Repeat("a", i%5) + string(rune('a'+i/5)) + string(rune('a'+i%26)) + ": {run: x}\n")
		}
		if _, err := ParseProject([]byte(b.String()), 5); err == nil || !strings.Contains(err.Error(), "at most 50") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestCheckSuiteReposM20(t *testing.T) {
	p, err := ParseProject([]byte("checks:\n  a: {run: x, repos: [Acme/Web]}\n  b: {run: make}\n"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSuiteRepos(p.Suites(), []string{"acme/web", "acme/api"}); err != nil {
		t.Errorf("a member, case-insensitive: %v", err)
	}
	if err := CheckSuiteRepos(p.Suites(), []string{"acme/api"}); err == nil || !strings.Contains(err.Error(), "checks.a: repos") {
		t.Errorf("a repository outside the project: %v", err)
	}
}

func TestMatchPathsM20(t *testing.T) {
	suite := Suite{Paths: []string{"**/*.go", "go.mod", "go.sum", "db/**", "web/src/*.ts"}}
	tests := []struct {
		changed []string
		want    bool
	}{
		{[]string{"main.go"}, true},
		{[]string{"internal/a/b.go"}, true},
		{[]string{"go.mod"}, true},
		{[]string{"db/migrations/001.sql"}, true},
		{[]string{"web/src/app.ts"}, true},
		{[]string{"web/src/deep/app.ts"}, false},
		{[]string{"frontend/app.tsx", "README.md"}, false},
		{[]string{"README.md", "cmd/x/main.go"}, true},
		{[]string{"sub/go.mod"}, false},
		{nil, false},
	}
	for _, tt := range tests {
		if got := MatchPaths(suite, tt.changed); got != tt.want {
			t.Errorf("MatchPaths(%v) = %v, want %v", tt.changed, got, tt.want)
		}
	}
	if !MatchPaths(Suite{}, []string{"anything"}) || !MatchPaths(Suite{}, nil) {
		t.Error("a suite without paths always runs")
	}
}

func TestSelectSuitesM20(t *testing.T) {
	p, err := ParseProject([]byte(checksExample), 5)
	if err != nil {
		t.Fatal(err)
	}
	suites := p.Suites() // api:e2e (phases []), backend:unit, frontend
	tests := []struct {
		name        string
		sel         SuiteSelector
		want        []string
		wantMissing []string
	}{
		{"phase run", SuiteSelector{Phase: PhaseRun}, []string{"backend:unit", "frontend"}, nil},
		{"phase queue", SuiteSelector{Phase: PhaseQueue}, []string{"backend:unit", "frontend"}, nil},
		{"one tag", SuiteSelector{Tags: []string{"backend"}}, []string{"backend:unit"}, nil},
		{"a tag two suites share", SuiteSelector{Tags: []string{"test"}}, []string{"backend:unit", "frontend"}, nil},
		{"any of several tags, once each", SuiteSelector{Tags: []string{"frontend", "test"}}, []string{"backend:unit", "frontend"}, nil},
		{"a tag selects a suite that runs in no phase", SuiteSelector{Tags: []string{"e2e"}}, []string{"api:e2e"}, nil},
		{"names in the order named", SuiteSelector{Names: []string{"frontend", "api:e2e"}}, []string{"frontend", "api:e2e"}, nil},
		{"a missing name", SuiteSelector{Names: []string{"frontend", "nope"}}, []string{"frontend"}, []string{"nope"}},
		{"no suite carries the tag", SuiteSelector{Tags: []string{"slow"}}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, missing := SelectSuites(suites, tt.sel)
			if names := suiteNames(got); !slices.Equal(names, tt.want) && (len(names) != 0 || len(tt.want) != 0) {
				t.Errorf("selected = %v, want %v", names, tt.want)
			}
			if !slices.Equal(missing, tt.wantMissing) {
				t.Errorf("missing = %v, want %v", missing, tt.wantMissing)
			}
		})
	}
}

func TestSuiteSelectorValidateM20(t *testing.T) {
	tests := []struct {
		name string
		sel  SuiteSelector
		want string // "" valid
	}{
		{"phase", SuiteSelector{Phase: "run"}, ""},
		{"tags", SuiteSelector{Tags: []string{"test"}}, ""},
		{"names", SuiteSelector{Names: []string{"a", "b:c"}}, ""},
		{"nothing", SuiteSelector{}, "exactly one"},
		{"two", SuiteSelector{Phase: "run", Tags: []string{"x"}}, "exactly one"},
		{"unknown phase", SuiteSelector{Phase: "merge"}, "must be run or queue"},
		{"bad tag", SuiteSelector{Tags: []string{"No"}}, "tags"},
		{"bad name", SuiteSelector{Names: []string{"No Way"}}, "not a suite name"},
		{"duplicate name", SuiteSelector{Names: []string{"a", "a"}}, "listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := tt.sel.validate()
			switch {
			case tt.want == "" && len(errs) > 0:
				t.Errorf("errors = %v", errs)
			case tt.want != "" && !strings.Contains(joinErrs(errs), tt.want):
				t.Errorf("errors = %v, want %q", errs, tt.want)
			}
		})
	}
}

func joinErrs(errs []error) string {
	var b strings.Builder
	for _, e := range errs {
		b.WriteString(e.Error() + "; ")
	}
	return b.String()
}

func TestSuiteJSONRoundTripM20(t *testing.T) {
	p, err := ParseProject([]byte(checksExample), 5)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p.Suites())
	if err != nil {
		t.Fatal(err)
	}
	var back []Suite
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	again, _ := json.Marshal(back)
	if string(raw) != string(again) {
		t.Errorf("round trip changed it:\n%s\n%s", raw, again)
	}
	// The distinction between all services and none, and between both phases and
	// only when named, survives a snapshot.
	front, _ := SuiteByName(back, "frontend")
	e2e, _ := SuiteByName(back, "api:e2e")
	if front.Services == nil || len(front.Services) != 0 || e2e.Services != nil || e2e.Phases == nil || len(e2e.Phases) != 0 {
		t.Errorf("frontend = %+v, api:e2e = %+v", front, e2e)
	}
}

func TestWorkflowCheckSuitesM20(t *testing.T) {
	p, err := ParseProject([]byte(checksExample), 5)
	if err != nil {
		t.Fatal(err)
	}
	wf := func(sel string) Workflow {
		w, err := ParseWorkflow([]byte("name: w\nversion: 1\nsteps:\n  - id: checks\n    gate: {type: command, suites: " + sel + "}\n"))
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if err := wf("{phase: run}").CheckSuites(p.Suites()); err != nil {
		t.Errorf("phase run: %v", err)
	}
	if err := wf("{names: [frontend]}").CheckSuites(p.Suites()); err != nil {
		t.Errorf("names: %v", err)
	}
	if err := wf("{names: [frontend, ghost]}").CheckSuites(p.Suites()); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Errorf("a missing suite: %v", err)
	}
	if err := wf("{tags: [slow]}").CheckSuites(p.Suites()); err == nil || !strings.Contains(err.Error(), "selects no suite") {
		t.Errorf("a tag nothing carries: %v", err)
	}
	// A workflow with raw commands and one without gates are not the check's concern.
	w, err := ParseWorkflow([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.CheckSuites(nil); err != nil {
		t.Errorf("a workflow without suite gates: %v", err)
	}
}

// M21 (D272): a benchmark gate must name a suite of the project.
func TestWorkflowCheckSuitesBenchmarkM21(t *testing.T) {
	p, err := ParseProject([]byte(checksExample), 5)
	if err != nil {
		t.Fatal(err)
	}
	wf := func(suite string) Workflow {
		w, err := ParseWorkflow([]byte("name: w\nversion: 1\nsteps:\n  - id: implement\n    agent: {role: coder}\n  - id: bench\n    gate: {type: benchmark, suite: " + suite + "}\n"))
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if err := wf("frontend").CheckSuites(p.Suites()); err != nil {
		t.Errorf("a declared suite: %v", err)
	}
	if err := wf("ghost").CheckSuites(p.Suites()); err == nil || !strings.Contains(err.Error(), `"ghost"`) {
		t.Errorf("a missing suite: %v", err)
	}
}
