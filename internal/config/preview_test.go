package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const previewBlock = `
checks:
  preview:seed: {run: [./seed.sh], phases: []}
stages:
  - name: preview
    driver: flux-preview
    url: http://goodreads-previews.stages.svc.cluster.local/pr-{changeRequest}
    preview:
      ttl: 24h
      maxPreviews: 3
      seed: preview:seed
      repos:
        - {repo: o/web, name: app, url: "http://web.stages.svc.cluster.local/pr-{changeRequest}"}
        - {repo: o/api}
        - {repo: o/mobile, preview: false}
`

// M20.1 (D260): the preview block parses, and its defaults fill in.
func TestPreviewSettings(t *testing.T) {
	p, err := ParseProject([]byte(previewBlock), 0)
	if err != nil {
		t.Fatalf("ParseProject: %v", err)
	}
	if err := ValidateStages(t.Context(), p.Stages, testDrivers(t)); err != nil {
		t.Fatalf("ValidateStages: %v", err)
	}
	got := p.Stages[0].PreviewSettings("o/web")
	if time.Duration(got.TTL) != 24*time.Hour || got.MaxPreviews != 3 || got.Seed != "preview:seed" || len(got.Repos) != 3 {
		t.Errorf("settings = %+v", got)
	}
	for repo, want := range map[string]PreviewRole{"o/web": PreviewRoleEntry, "O/API": PreviewRoleDeployed, "o/mobile": PreviewRoleNever, "o/other": PreviewRoleNever} {
		if r := got.Role(repo); r != want {
			t.Errorf("Role(%s) = %q, want %q", repo, r, want)
		}
	}
	if e := got.Entries(); len(e) != 1 || e[0].Repo != "o/web" || e[0].UpstreamFor(12) != "http://web.stages.svc.cluster.local/pr-12" {
		t.Errorf("entries = %+v", e)
	}
	if d := got.Deployed(); len(d) != 2 || d[0].Repo != "o/web" || d[1].Repo != "o/api" {
		t.Errorf("deployed = %+v", d)
	}
}

func TestPreviewSettingsDefaults(t *testing.T) {
	p := parseStages(t, "stages:\n  - {name: preview, driver: flux-preview, url: 'http://x.svc/pr-{changeRequest}'}\n")
	got := p.Stages[0].PreviewSettings("o/web")
	if time.Duration(got.TTL) != 72*time.Hour || got.MaxPreviews != 2 || got.Seed != "" {
		t.Errorf("settings = %+v", got)
	}
	if len(got.Repos) != 1 || got.Repos[0] != (PreviewRepo{Repo: "o/web", Name: "app", URL: "http://x.svc/pr-{changeRequest}"}) {
		t.Errorf("repos = %+v", got.Repos)
	}
	if got.Role("o/web") != PreviewRoleEntry || got.Role("o/api") != PreviewRoleNever {
		t.Error("the primary alone is the entry point")
	}
	if p.Stages[0].Preview != nil {
		t.Error("PreviewSettings changed the stage")
	}
	// An entry point without a name is "app"; the stage's settings stay as given.
	q := parseStages(t, "stages:\n  - name: preview\n    driver: flux-preview\n    preview: {repos: [{repo: o/web, url: 'http://x'}]}\n")
	if r := q.Stages[0].PreviewSettings("o/web").Repos[0]; r.Name != "app" {
		t.Errorf("name = %q", r.Name)
	}
}

// M20.1 (D260): the block is checked when the config is saved.
func TestPreviewBlockRejects(t *testing.T) {
	stage := func(block string) string {
		return "checks: {seed: {run: [x], phases: []}}\nstages:\n  - name: preview\n    driver: flux-preview\n    url: http://x.svc/pr-{changeRequest}\n    preview: " + block + "\n"
	}
	tests := []struct{ name, yaml, want string }{
		{"ttl too short", stage("{ttl: 1m}"), "preview.ttl"},
		{"ttl too long", stage("{ttl: 800h}"), "preview.ttl"},
		{"ttl not a duration", stage("{ttl: soon}"), "invalid duration"},
		{"too many previews", stage("{maxPreviews: 11}"), "preview.maxPreviews"},
		{"negative previews", stage("{maxPreviews: -1}"), "preview.maxPreviews"},
		{"bad seed name", stage("{seed: 'Not A Suite'}"), "is not a suite name"},
		{"unknown seed suite", stage("{seed: nope}"), `preview.seed "nope" is not a suite`},
		{"unknown key", stage("{retention: 1d}"), "unknown field"},
		{"repo required", stage("{repos: [{url: 'http://x'}]}"), "repo is required"},
		{"repo twice", stage("{repos: [{repo: o/a, url: 'http://x'}, {repo: O/A}]}"), "listed twice"},
		{"bad entry name", stage("{repos: [{repo: o/a, name: Admin, url: 'http://x'}]}"), "name"},
		{"duplicate entry name", stage("{repos: [{repo: o/a, url: 'http://x'}, {repo: o/b, name: app, url: 'http://y'}]}"), "used twice"},
		{"name without url", stage("{repos: [{repo: o/a, url: 'http://x'}, {repo: o/b, name: admin}]}"), "needs a url"},
		{"never with url", stage("{repos: [{repo: o/a, url: 'http://x'}, {repo: o/b, url: 'http://y', preview: false}]}"), "never deployed"},
		{"bad url", stage("{repos: [{repo: o/a, url: 'ftp://x'}]}"), "url"},
		{"url with credentials", stage("{repos: [{repo: o/a, url: 'http://u:p@x'}]}"), "credentials"},
		{"no entry point", stage("{repos: [{repo: o/a}]}"), "no entry point"},
		{"no entry point at all", "stages:\n  - name: preview\n    driver: flux-preview\n    preview: {ttl: 24h}\n", "needs an entry point"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseProject([]byte(tt.yaml), 0)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ParseProject = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// The block belongs to a preview stage: a release stage with one is refused
// once its driver is known.
func TestPreviewBlockOnlyOnPreviewStage(t *testing.T) {
	p, err := ParseProject([]byte("stages:\n  - {name: stg, driver: flux, url: 'https://x', preview: {ttl: 24h}}\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	err = ValidateStages(t.Context(), p.Stages, testDrivers(t))
	if err == nil || !strings.Contains(err.Error(), "only a preview stage has a preview block") {
		t.Errorf("ValidateStages = %v", err)
	}
}

// The listed repositories are the project's, checked once they are known.
func TestValidatePreviewRepos(t *testing.T) {
	p := parseStages(t, previewBlock)
	if err := ValidatePreviewRepos(p.Stages[0], []string{"o/web", "O/API", "o/mobile"}); err != nil {
		t.Errorf("ValidatePreviewRepos = %v", err)
	}
	err := ValidatePreviewRepos(p.Stages[0], []string{"o/web"})
	if err == nil || !strings.Contains(err.Error(), `"o/api" is not a repository of the project`) || !strings.Contains(err.Error(), `"o/mobile"`) {
		t.Errorf("ValidatePreviewRepos = %v", err)
	}
	if err := ValidatePreviewRepos(Stage{Name: "x"}, nil); err != nil {
		t.Errorf("a stage without a block = %v", err)
	}
}

func TestProjectStagesChecksPreviewRepos(t *testing.T) {
	p := parseStages(t, previewBlock)
	if _, err := ProjectStages(t.Context(), p, []RepoStages{{Repo: "o/web", Primary: true, Stages: p.Stages}, {Repo: "o/api"}, {Repo: "o/mobile"}}, testDrivers(t)); err != nil {
		t.Errorf("ProjectStages = %v", err)
	}
	_, err := ProjectStages(t.Context(), p, []RepoStages{{Repo: "o/web", Primary: true, Stages: p.Stages}}, testDrivers(t))
	if err == nil || !strings.Contains(err.Error(), "is not a repository of the project") {
		t.Errorf("ProjectStages = %v, want the unlinked repositories refused", err)
	}
}

// D158 kept as an alias: off turns environments off, the rest leaves them on.
func TestEnvironmentsEnabled(t *testing.T) {
	for mode, want := range map[string]bool{"": true, "auto": true, "human": true, "off": false} {
		if got := (Project{PreviewChecks: mode}).EnvironmentsEnabled(); got != want {
			t.Errorf("previewChecks %q: environments = %v, want %v", mode, got, want)
		}
	}
	if p := parseStages(t, "previewChecks: off\n"); p.EnvironmentsEnabled() {
		t.Error("previewChecks: off leaves environments on")
	}
}

// A snapshot carries the block and replays what an older control plane wrote.
func TestPreviewBlockRoundTrips(t *testing.T) {
	p := parseStages(t, previewBlock)
	raw, err := json.Marshal(p.Stages[0])
	if err != nil {
		t.Fatal(err)
	}
	var back Stage
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"ttl":"24h0m0s"`) || back.Preview == nil || back.Preview.MaxPreviews != 3 || len(back.Preview.Repos) != 3 {
		t.Errorf("round trip = %s -> %+v", raw, back.Preview)
	}
	old, _ := json.Marshal(Stage{Name: "preview", Driver: "flux-preview"})
	if strings.Contains(string(old), "preview\":") && strings.Contains(string(old), `"preview":{`) {
		t.Errorf("a stage without the block writes one: %s", old)
	}
}
