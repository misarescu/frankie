package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestParseProjectServices(t *testing.T) {
	p, err := ParseProject([]byte(`
services:
  - postgres:17
  - name: cache
    image: docker.io/library/redis:7.4
    env: {REDIS_ARGS: "--save ''"}
  - image: ghcr.io/acme/fake-smtp:1.2
    port: 2525
`), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Services) != 3 {
		t.Fatalf("services = %+v", p.Services)
	}
	pg, cache, smtp := p.Services[0], p.Services[1], p.Services[2]

	t.Run("shorthand gets catalog defaults", func(t *testing.T) {
		if pg.Name != "postgres" || pg.Image != "postgres:17" || pg.Port != 5432 || pg.RunAsUser == nil || *pg.RunAsUser != 999 ||
			pg.Env["POSTGRES_HOST_AUTH_METHOD"] != "trust" || pg.DataDir == "" {
			t.Errorf("postgres = %+v", pg)
		}
	})
	t.Run("object keeps its name and env, catalog fills the rest", func(t *testing.T) {
		if cache.Name != "cache" || cache.Port != 6379 || cache.Env["REDIS_ARGS"] != "--save ''" || cache.DataDir != "/data" {
			t.Errorf("cache = %+v", cache)
		}
	})
	t.Run("unknown image runs as declared", func(t *testing.T) {
		if smtp.Name != "fake-smtp" || smtp.Port != 2525 || smtp.RunAsUser != nil || smtp.DataDir != "" {
			t.Errorf("smtp = %+v", smtp)
		}
	})
}

func TestParseProjectRepoEnvOverridesCatalog(t *testing.T) {
	p, err := ParseProject([]byte("services:\n  - image: postgres:17\n    env: {POSTGRES_DB: app}\n"), 1)
	if err != nil {
		t.Fatal(err)
	}
	env := p.Services[0].Env
	if env["POSTGRES_DB"] != "app" || env["POSTGRES_HOST_AUTH_METHOD"] != "trust" {
		t.Errorf("env = %v", env)
	}
	// The catalog map itself must not be modified.
	if _, leaked := catalog["postgres"].env["POSTGRES_DB"]; leaked {
		t.Error("repo env leaked into the catalog")
	}
}

func TestParseProjectEmpty(t *testing.T) {
	for _, raw := range []string{"", "services: []\n", "# nothing yet\n"} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || len(p.Services) != 0 {
			t.Errorf("%q: %+v, %v", raw, p, err)
		}
	}
}

func TestParseProjectRejects(t *testing.T) {
	tests := []struct {
		name, raw, want string
		max             int
	}{
		{"too many services", "services: [postgres:17, redis:7]\n", "platform allows 1", 1},
		{"unknown top-level field", "servcies: [postgres:17]\n", "servcies", 2},
		{"negative issue budget", "budgets: {issueUSD: -1}\n", "budgets.issueUSD", 2},
		{"huge issue budget", "budgets: {issueUSD: 5000}\n", "budgets.issueUSD", 2},
		{"unknown budget", "budgets: {releaseUSD: 5}\n", "releaseUSD", 2},
		{"unknown service field", "services:\n  - image: postgres:17\n    command: [sh]\n", "command", 2},
		{"bad image", "services: [\"postgres 17\"]\n", "not an image reference", 2},
		{"duplicate name", "services: [postgres:16, postgres:17]\n", "duplicate name", 2},
		{"bad name", "services:\n  - name: Main_DB\n    image: postgres:17\n", "DNS label", 2},
		{"bad port", "services:\n  - image: x:1\n    port: 70000\n", "out of range", 2},
		{"bad env name", "services:\n  - image: x:1\n    env: {\"A-B\": x}\n", "env name", 2},
		{"not yaml", "services: [\n", ".factory/config.yaml", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseProject([]byte(tt.raw), tt.max)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestRepositoryName(t *testing.T) {
	for in, want := range map[string]string{
		"postgres:17":                          "postgres",
		"docker.io/library/postgres:17.2":      "postgres",
		"localhost:5000/team/redis:7":          "redis",
		"postgres@sha256:abc":                  "postgres",
		"registry.example.com:443/a/b/svc:1.0": "svc",
	} {
		if got := repositoryName(in); got != want {
			t.Errorf("repositoryName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseProjectWorkflow(t *testing.T) {
	p, err := ParseProject([]byte("workflow: default-build\n"), 0)
	if err != nil || p.Workflow != "default-build" {
		t.Fatalf("p = %+v, err = %v", p, err)
	}
	// M6 (D94): a definition per issue type.
	// D214: the generic type names a workflow like the labels do.
	if p, err = ParseProject([]byte("workflows: {issue: lite}\n"), 0); err != nil || p.WorkflowFor("issue") != "lite" {
		t.Fatalf("workflows: {issue: lite}: %+v, %v", p, err)
	}
	p, err = ParseProject([]byte("workflow: fast\nworkflows: {bug: bug-fix}\n"), 0)
	if err != nil || p.WorkflowFor("bug") != "bug-fix" || p.WorkflowFor("task") != "fast" || (Project{}).WorkflowFor("bug") != "" {
		t.Fatalf("p = %+v, err = %v", p, err)
	}
	for _, raw := range []string{"workflows: {feature: x}\n", "workflows: {bug: ../evil}\n"} {
		if _, err := ParseProject([]byte(raw), 0); err == nil || !strings.Contains(err.Error(), "workflows") {
			t.Errorf("%q: %v", raw, err)
		}
	}
	if _, err := ParseProject([]byte("workflow: ../evil\n"), 0); err == nil || !strings.Contains(err.Error(), "workflow:") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseProjectDependencies(t *testing.T) {
	p, err := ParseProject([]byte(`
dependencies:
  files: [mise.toml, go.mod, go.sum, "web/**/package.json", web/bun.lock]
  run: mise run deps:warm
`), 0)
	if err != nil {
		t.Fatal(err)
	}
	d := p.Dependencies
	if d == nil || d.Run != "mise run deps:warm" || len(d.Files) != 5 {
		t.Fatalf("dependencies = %+v", d)
	}
	for path, want := range map[string]bool{"go.mod": true, "web/package.json": true, "web/app/package.json": true, "web/bun.lock": true,
		"main.go": false, "web/src/App.tsx": false, "sub/go.mod": false} {
		if got := d.Matches(path); got != want {
			t.Errorf("Matches(%q) = %v", path, got)
		}
	}

	for raw, want := range map[string]string{
		"dependencies: {run: x}\n":                            "at least one file",
		"dependencies: {files: [go.mod]}\n":                   "run: is required",
		"dependencies: {files: [../go.mod], run: x}\n":        ". or .. segment",
		"dependencies: {files: [go.mod], run: x, cache: y}\n": "unknown field",
	} {
		if _, err := ParseProject([]byte(raw), 0); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", raw, err, want)
		}
	}
}

// D53: a project may cap what each issue spends on models.
func TestParseProjectBudgets(t *testing.T) {
	p, err := ParseProject([]byte("budgets: {issueUSD: 12.5}\n"), 2)
	if err != nil || p.Budgets.IssueUSD != 12.5 {
		t.Fatalf("project = %+v, err = %v", p, err)
	}
	if p, err := ParseProject(nil, 2); err != nil || p.Budgets.IssueUSD != 0 {
		t.Fatalf("no budgets: %+v, %v", p, err)
	}
}

// D64: spec approval is opt-in per project.
func TestParseProjectSpecApproval(t *testing.T) {
	for raw, want := range map[string]bool{
		"": false, "specApproval: off\n": false, "specApproval: \"off\"\n": false, "specApproval: false\n": false,
		"specApproval: required\n": true, "specApproval: true\n": true,
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.RequiresSpecApproval() != want {
			t.Errorf("%q: required = %v, %v; want %v", raw, p.RequiresSpecApproval(), err, want)
		}
	}
	if _, err := ParseProject([]byte("specApproval: always\n"), 2); err == nil || !strings.Contains(err.Error(), "specApproval") {
		t.Errorf("unknown value: err = %v", err)
	}
}

// M21 (D273): plans wait for approval unless the project says auto; YAML's
// booleans read as for specApproval, true being the default.
func TestParseProjectPlanApproval(t *testing.T) {
	for raw, want := range map[string]string{
		"": "required", "planApproval: required\n": "required", "planApproval: true\n": "required",
		"planApproval: auto\n": "auto", "planApproval: false\n": "auto",
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.PlanApprovalMode() != want {
			t.Errorf("%q: mode = %q, %v; want %q", raw, p.PlanApprovalMode(), err, want)
		}
	}
	if _, err := ParseProject([]byte("planApproval: always\n"), 2); err == nil || !strings.Contains(err.Error(), "planApproval") {
		t.Errorf("unknown value: err = %v", err)
	}
}

// M21 (D270): triage is off unless the project says auto or confirm; YAML's
// unquoted off reads as false.
func TestParseProjectTriage(t *testing.T) {
	for raw, want := range map[string]string{
		"": "off", "triage: off\n": "off", "triage: false\n": "off", "triage: auto\n": "auto", "triage: confirm\n": "confirm",
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.TriageMode() != want {
			t.Errorf("%q: mode = %q, %v; want %q", raw, p.TriageMode(), err, want)
		}
	}
	for _, raw := range []string{"triage: always\n", "triage: true\n"} {
		if _, err := ParseProject([]byte(raw), 2); err == nil || !strings.Contains(err.Error(), "triage") {
			t.Errorf("%q: err = %v", raw, err)
		}
	}
}

// M5.2 (D80): a project adds plain hostnames to the platform's egress list.
// M6 (D88): a project picks how the merge queue merges; squash by default.
func TestParseProjectMerge(t *testing.T) {
	for raw, want := range map[string]domain.MergeMethod{
		"": domain.MergeSquash, "merge: {method: squash}\n": domain.MergeSquash,
		"merge: {method: rebase}\n": domain.MergeRebase, "merge: {method: merge}\n": domain.MergeCommit,
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.MergeMethod() != want {
			t.Errorf("%q: %s, %v; want %s", raw, p.MergeMethod(), err, want)
		}
	}
	// M7 (D120): the project bounds what is read of failed CI checks' logs.
	p, err := ParseProject([]byte("merge: {ciLogs: {checks: 1, jobs: 4, lines: 200, bytes: 12000}}\n"), 2)
	if want := (domain.CILogLimits{Checks: 1, Jobs: 4, Lines: 200, Bytes: 12000}); err != nil || p.Merge.CILogs != want {
		t.Errorf("ciLogs = %+v, %v; want %+v", p.Merge.CILogs, err, want)
	}
	for _, raw := range []string{"merge: {method: fast-forward}\n", "merge: {strategy: squash}\n",
		"merge: {ciLogs: {lines: 5000}}\n", "merge: {ciLogs: {checks: -1}}\n", "merge: {ciLogs: {tail: 10}}\n"} {
		if _, err := ParseProject([]byte(raw), 2); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
}

// M16 (D206): merge.batch.maxSize is 0..10, and above 1 needs a method whose
// merge keeps the tested ancestry.
func TestParseProjectMergeBatch(t *testing.T) {
	for raw, want := range map[string]int{
		"": 0, "merge: {batch: {maxSize: 0}}\n": 0, "merge: {batch: {maxSize: 1}}\n": 1, "merge: {batch: {maxSize: 3}}\n": 3,
		"merge: {method: merge, batch: {maxSize: 10}}\n": 10, "merge: {method: squash, batch: {maxSize: 2}}\n": 2,
		"merge: {method: rebase, batch: {maxSize: 1}}\n": 1,
		"merge: {batch: {maxSize: 3, wait: 10m}}\n":      3, "merge: {batch: {maxSize: 3, wait: 0s}}\n": 3,
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.Merge.Batch.MaxSize != want {
			t.Errorf("%q: %d, %v; want %d", raw, p.Merge.Batch.MaxSize, err, want)
		}
	}
	for raw, msg := range map[string]string{
		"merge: {method: rebase, batch: {maxSize: 2}}\n": "not rebase",
		"merge: {batch: {maxSize: 11}}\n":                "between 0 and 10",
		"merge: {batch: {maxSize: -1}}\n":                "between 0 and 10",
		"merge: {batch: {size: 3}}\n":                    "",
		"merge: {batch: {wait: 10m}}\n":                  "needs merge.batch.maxSize above 1",
		"merge: {batch: {maxSize: 1, wait: 5m}}\n":       "needs merge.batch.maxSize above 1",
		"merge: {batch: {maxSize: 3, wait: 2h}}\n":       "between 0 and 1h0m0s",
		"merge: {batch: {maxSize: 3, wait: soon}}\n":     "not a duration",
		"merge: {batch: {maxSize: 3, wait: -1m}}\n":      "between 0",
	} {
		_, err := ParseProject([]byte(raw), 2)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err = %v; want one mentioning %q", raw, err, msg)
		}
	}
}

func TestParseProjectEgress(t *testing.T) {
	p, err := ParseProject([]byte("egress:\n  allow: [nodejs.org, registry.npmjs.org]\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Egress.Allow, []string{"nodejs.org", "registry.npmjs.org"}) {
		t.Errorf("egress.allow = %v", p.Egress.Allow)
	}
	for name, body := range map[string]string{
		"wildcard":      "egress:\n  allow: ['*.npmjs.org']\n",
		"ip":            "egress:\n  allow: [10.0.0.1]\n",
		"url":           "egress:\n  allow: ['https://nodejs.org']\n",
		"unknown field": "egress:\n  deny: [nodejs.org]\n",
	} {
		if _, err := ParseProject([]byte(body), 0); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// M6 (D92): a project opts into approving change requests before they merge;
// an issue label overrides it either way.
func TestParseProjectMergeApproval(t *testing.T) {
	for raw, want := range map[string]bool{
		"": false, "mergeApproval: off\n": false, "mergeApproval: false\n": false,
		"mergeApproval: required\n": true, "mergeApproval: true\n": true,
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.MergeApprovalRequired(nil) != want {
			t.Errorf("%q: %v, %v; want %v", raw, p.MergeApprovalRequired(nil), err, want)
		}
	}
	if _, err := ParseProject([]byte("mergeApproval: sometimes\n"), 2); err == nil || !strings.Contains(err.Error(), "mergeApproval") {
		t.Errorf("bad value: %v", err)
	}
	on, _ := ParseProject([]byte("mergeApproval: required\n"), 2)
	if on.MergeApprovalRequired([]string{LabelNoMergeApproval}) || !(Project{}).MergeApprovalRequired([]string{"factory", LabelNeedsMergeApproval}) {
		t.Error("labels do not override the project")
	}
}

// M12 (D151, D158): a project says how change requests no run opened are
// checked; auto is the default and an unquoted off is the YAML boolean.
func TestParseProjectPreviewChecks(t *testing.T) {
	for raw, want := range map[string]string{
		"": PreviewChecksAuto, "previewChecks: auto\n": PreviewChecksAuto, "previewChecks: human\n": PreviewChecksHuman,
		"previewChecks: off\n": PreviewChecksOff, "previewChecks: \"off\"\n": PreviewChecksOff, "previewChecks: true\n": PreviewChecksAuto,
	} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.PreviewChecksMode() != want {
			t.Errorf("%q: %q, %v; want %q", raw, p.PreviewChecksMode(), err, want)
		}
	}
	if _, err := ParseProject([]byte("previewChecks: sometimes\n"), 2); err == nil || !strings.Contains(err.Error(), "previewChecks") {
		t.Errorf("bad value: %v", err)
	}
}

// M7 (D129): a project turns the release agent on; it needs stages.
func TestParseProjectRelease(t *testing.T) {
	const stages = `
stages:
  - {name: staging, driver: flux, url: "http://stg"}
`
	p, err := ParseProject([]byte("release: {agent: true}"+stages), 3)
	if err != nil || !p.Release.Agent {
		t.Fatalf("release = %+v, err %v", p.Release, err)
	}
	if p, err := ParseProject([]byte(stages), 3); err != nil || p.Release.Agent {
		t.Errorf("default release = %+v, err %v", p.Release, err)
	}
	for _, tt := range []struct{ raw, want string }{
		{"release: {agent: true}", "the release agent needs stages"},
		{"release: {agent: true, notes: always}" + stages, "unknown field"},
	} {
		if _, err := ParseProject([]byte(tt.raw), 3); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: err = %v, want %q", tt.raw, err, tt.want)
		}
	}
}

// D159: flags are off unless the project turns them on; the file is checked strictly.
func TestParseProjectFlags(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "flags: {}\n": false, "flags:\n  enabled: false\n": false, "flags:\n  enabled: true\n": true} {
		p, err := ParseProject([]byte(raw), 2)
		if err != nil || p.Flags.Enabled != want {
			t.Errorf("%q: enabled = %v, %v; want %v", raw, p.Flags.Enabled, err, want)
		}
	}
	for _, raw := range []string{"flags:\n  enabled: sometimes\n", "flags:\n  enable: true\n", "flags: yes\n"} {
		if _, err := ParseProject([]byte(raw), 2); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

// D233 (3): tracker.statuses names a tracker status per write, checked at save
// time.
func TestParseProjectTrackerStatuses(t *testing.T) {
	p, err := ParseProject([]byte("tracker:\n  statuses:\n    start: In Progress\n    cancel: \"Won't do\"\n"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Tracker.Statuses.Names(); len(got) != 2 || got["start"] != "In Progress" || got["cancel"] != "Won't do" || got["complete"] != "" {
		t.Errorf("Names = %v, want start and cancel only", got)
	}
	if none, _ := ParseProject([]byte(""), 2); none.Tracker.Statuses.Names() != nil {
		t.Errorf("no statuses: Names = %v, want nil", none.Tracker.Statuses.Names())
	}
	for name, tt := range map[string]struct{ raw, want string }{
		"unknown status":    {"tracker: {statuses: {finish: Done}}\n", "finish"},
		"unknown tracker":   {"tracker: {board: x}\n", "board"},
		"padded name":       {"tracker: {statuses: {start: \" Doing\"}}\n", "tracker.statuses.start"},
		"control character": {"tracker: {statuses: {complete: \"Do\\tne\"}}\n", "tracker.statuses.complete"},
		"too long":          {"tracker: {statuses: {cancel: " + strings.Repeat("x", 101) + "}}\n", "tracker.statuses.cancel"},
	} {
		if _, err := ParseProject([]byte(tt.raw), 2); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want containing %q", name, err, tt.want)
		}
	}
}
