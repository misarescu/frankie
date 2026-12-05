package config

import (
	"strings"
	"testing"
)

const verifyStages = `
stages:
  - name: staging
    driver: flux
    url: https://stg.example.com
  - name: production
    driver: flux
    url: https://example.com
  - name: preview
    driver: flux-preview
    url: https://pr-{changeRequest}.example.com
  - name: bare
    driver: flux
`

func TestParseProjectVerify(t *testing.T) { // M20, D246
	p, err := ParseProject([]byte(verifyStages+`
verify:
  image: {setup: .factory/verify/setup.sh}
  maintain: {schedule: "0 5 * * 2"}
  targets:
    - name: staging
      schedule: "0 3 * * *"
      afterRelease: true
      budgetUSD: 5
    - name: prod-smoke
      stage: production
      onDemand: false
      schedule: "*/30 * * * *"
    - name: external
      url: https://other.example.com/app
`), 3)
	if err != nil {
		t.Fatal(err)
	}
	v := p.Verify
	if !v.Configured() || len(v.Targets) != 3 || v.Image.Setup != ".factory/verify/setup.sh" || v.MaintainSchedule() != "0 5 * * 2" {
		t.Fatalf("verify = %+v", v)
	}
	stg, ok := v.Target("staging")
	if !ok || stg.StageName() != "staging" || !stg.OnDemandAllowed() || !stg.AfterRelease || stg.BudgetUSD != 5 || stg.BaseURL(p.Stages) != "https://stg.example.com" {
		t.Errorf("staging = %+v", stg)
	}
	smoke, _ := v.Target("prod-smoke")
	if smoke.StageName() != "production" || smoke.OnDemandAllowed() || smoke.BaseURL(p.Stages) != "https://example.com" {
		t.Errorf("prod-smoke = %+v", smoke)
	}
	ext, _ := v.Target("external")
	if ext.BaseURL(p.Stages) != "https://other.example.com/app" || !ext.OnDemandAllowed() || ext.BudgetUSD != 0 {
		t.Errorf("external = %+v", ext)
	}
	if _, ok := v.Target("nope"); ok {
		t.Error("Target found a target that is not there")
	}
}

func TestParseProjectVerifyDefaults(t *testing.T) { // M20, D246
	p, err := ParseProject([]byte("verify:\n  targets:\n    - {name: staging, url: \"https://a.example.com\"}\n"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Verify.MaintainSchedule(); got != DefaultMaintainSchedule {
		t.Errorf("default maintain schedule = %q", got)
	}
	empty, err := ParseProject([]byte("verify:\n  maintain: {schedule: \"\"}\n"), 3)
	if err != nil || empty.Verify.MaintainSchedule() != "" || empty.Verify.Configured() {
		t.Errorf("empty schedule: %q, %v", empty.Verify.MaintainSchedule(), err)
	}
	none, err := ParseProject([]byte(""), 3)
	if err != nil || none.Verify.Configured() || none.Verify.MaintainSchedule() != DefaultMaintainSchedule {
		t.Errorf("no verify: %+v, %v", none.Verify, err)
	}
}

func TestParseProjectVerifyRejects(t *testing.T) { // M20, D246
	digest := strings.Repeat("a", 64)
	tests := []struct{ name, raw, want string }{
		{"unknown field", "verify:\n  tragets: []\n", "tragets"},
		{"unknown target field", verifyStages + "verify:\n  targets:\n    - {name: staging, cron: x}\n", "cron"},
		{"bad name", verifyStages + "verify:\n  targets:\n    - {name: Staging, url: \"https://a.example.com\"}\n", "name"},
		{"duplicate", verifyStages + "verify:\n  targets:\n    - {name: staging}\n    - {name: staging}\n", "duplicate target name"},
		{"unknown stage no url", verifyStages + "verify:\n  targets:\n    - {name: qa}\n", "not one of the project's stages and no url"},
		{"stage without url", verifyStages + "verify:\n  targets:\n    - {name: bare}\n", "has no url"},
		{"preview stage", verifyStages + "verify:\n  targets:\n    - {name: preview}\n", "preview per change request"},
		{"bad url", "verify:\n  targets:\n    - {name: qa, url: \"ftp://x\"}\n", "http or https"},
		{"url with credentials", "verify:\n  targets:\n    - {name: qa, url: \"https://u:p@x.example.com\"}\n", "credentials"},
		{"bad cron", verifyStages + "verify:\n  targets:\n    - {name: staging, schedule: \"every day\"}\n", "5 fields"},
		{"never cron", verifyStages + "verify:\n  targets:\n    - {name: staging, schedule: \"0 0 31 2 *\"}\n", "never fires"},
		{"after release on url-only target", "verify:\n  targets:\n    - {name: qa, url: \"https://x.example.com\", afterRelease: true}\n", "afterRelease needs"},
		{"nothing starts it", verifyStages + "verify:\n  targets:\n    - {name: staging, onDemand: false}\n", "nothing would ever start"},
		{"negative budget", verifyStages + "verify:\n  targets:\n    - {name: staging, budgetUSD: -1}\n", "budgetUSD"},
		{"huge budget", verifyStages + "verify:\n  targets:\n    - {name: staging, budgetUSD: 1001}\n", "budgetUSD"},
		{"too many targets", "verify:\n  targets:\n" + strings.Repeat("    - {name: a, url: \"https://x.example.com\"}\n", MaxVerifyTargets+1), "at most 10"},
		{"image forms exclusive", "verify:\n  image: {setup: .factory/verify/s.sh, ref: \"ghcr.io/a/b@sha256:" + digest + "\"}\n", "exclusive"},
		{"setup escapes", "verify:\n  image: {setup: ../x.sh}\n", "inside the repository"},
		{"setup absolute", "verify:\n  image: {setup: /x.sh}\n", "inside the repository"},
		{"ref by tag", "verify:\n  image: {ref: \"ghcr.io/a/b:latest\"}\n", "pinned by digest"},
		{"ref short digest", "verify:\n  image: {ref: \"ghcr.io/a/b@sha256:abc\"}\n", "pinned by digest"},
		{"bad maintain cron", "verify:\n  maintain: {schedule: \"nope\"}\n", "verify.maintain.schedule"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseProject([]byte(tc.raw), 3)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestParseProjectVerifyImageRef(t *testing.T) { // M20, D246
	raw := "verify:\n  image: {ref: \"ghcr.io/acme/verifier@sha256:" + strings.Repeat("0", 64) + "\"}\n"
	p, err := ParseProject([]byte(raw), 3)
	if err != nil || !strings.HasPrefix(p.Verify.Image.Ref, "ghcr.io/acme/verifier@sha256:") {
		t.Fatalf("ref: %+v, %v", p.Verify.Image, err)
	}
}

func TestValidVerifyTargetName(t *testing.T) { // M20, D247
	for s, want := range map[string]bool{"staging": true, "prod-smoke": true, "a1": true, "": false, "Staging": false, "1a": false,
		"a_b": false, strings.Repeat("a", 41): false, strings.Repeat("a", 40): true} {
		if got := ValidVerifyTargetName(s); got != want {
			t.Errorf("ValidVerifyTargetName(%q) = %v, want %v", s, got, want)
		}
	}
}
