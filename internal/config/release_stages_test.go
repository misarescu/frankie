package config

import (
	"slices"
	"strings"
	"testing"
)

func parseStages(t *testing.T, yaml string) Project {
	t.Helper()
	p, err := ParseProject([]byte(yaml), 0)
	if err != nil {
		t.Fatalf("ParseProject: %v", err)
	}
	return p
}

func stageNames(stages []OwnedStage) []string {
	var out []string
	for _, s := range stages {
		out = append(out, s.Repo+":"+s.Stage.Name)
	}
	return out
}

// M15.1, D185: a member's own configuration may declare stages, and a release
// runs the repositories' stages in the project's order, the progressive stage
// last of all.
func TestProjectStagesOrder(t *testing.T) {
	primary := parseStages(t, "flags: {enabled: true}\n"+rolloutStages)
	member := parseStages(t, `
workflow: mobile
egress: {allow: [registry.example.com]}
stages:
  - {name: mobile-beta, driver: plain}
  - {name: mobile-store, driver: plain, gate: human}
`)
	got, err := ProjectStages(t.Context(), primary, []RepoStages{
		{Repo: "o/api", Primary: true, Stages: primary.Stages},
		{Repo: "o/mobile", Stages: member.Stages},
	}, testDrivers(t))
	if err != nil {
		t.Fatalf("ProjectStages: %v", err)
	}
	want := []string{"o/api:staging", "o/api:prod", "o/mobile:mobile-beta", "o/mobile:mobile-store", "o/api:rollout"}
	if !slices.Equal(stageNames(got), want) {
		t.Errorf("order = %v, want %v", stageNames(got), want)
	}
	if got[3].Stage.Gate != GateHuman {
		t.Errorf("a member's stage keeps its gate: %+v", got[3].Stage)
	}
}

func TestProjectStagesRejects(t *testing.T) {
	primary := parseStages(t, "flags: {enabled: true}\nstages: [{name: staging, driver: flux}, {name: r1, driver: flagd, steps: [{name: full}]}]")
	tests := []struct{ name, member, want string }{
		{"a name declared twice", "stages: [{name: staging, driver: plain}]", "o/api also declares it"},
		{"a preview in a member", "stages: [{name: pr, driver: flux-preview}]", "a preview stage belongs to the project's primary repository"},
		{"a member's stages are checked", "stages: [{name: x, driver: plain, rollback: true}]", "o/mobile: .factory/config.yaml: stages.x: driver plain cannot roll back"},
		{"a second progressive stage", "stages: [{name: r2, driver: flagd, steps: [{name: full}]}]", "at most one progressive stage"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			member := parseStages(t, tt.member)
			_, err := ProjectStages(t.Context(), primary, []RepoStages{
				{Repo: "o/api", Primary: true, Stages: primary.Stages},
				{Repo: "o/mobile", Stages: member.Stages},
			}, testDrivers(t))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ProjectStages = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// A project with one repository is as before: its stages, in order.
func TestProjectStagesOneRepository(t *testing.T) {
	p := parseStages(t, goodreadsStages)
	got, err := ProjectStages(t.Context(), p, []RepoStages{{Repo: "o/api", Primary: true, Stages: p.Stages}}, testDrivers(t))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"o/api:preview", "o/api:staging", "o/api:prod"}; !slices.Equal(stageNames(got), want) {
		t.Errorf("stages = %v, want %v", stageNames(got), want)
	}
	release := ReleaseOwnedStages(got, testDrivers(t))
	if want := []string{"o/api:staging", "o/api:prod"}; !slices.Equal(stageNames(release), want) {
		t.Errorf("release stages = %v, want %v", stageNames(release), want)
	}
}
