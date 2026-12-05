package config

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
)

// stepper is a progressive driver that wants a config key per audience a step
// opens the flag to, as the flagd driver does with its rules (D160).
type stepper struct{ driverstest.Fake }

func (s *stepper) ValidateSteps(config json.RawMessage, steps []drivers.RolloutStep) error {
	for _, st := range steps {
		if st.Name == StepInternal && !strings.Contains(string(config), `"internal"`) {
			return errors.New("step internal needs the internal rule")
		}
	}
	return nil
}

// testDrivers registers fakes shaped like M7's drivers, plus one that can do nothing.
func testDrivers(t *testing.T) *drivers.Registry {
	t.Helper()
	r, err := drivers.NewRegistry(
		&driverstest.Fake{DriverName: "flux", Caps: drivers.Capabilities{Rollback: true, Health: true}, RejectKey: "token"},
		&driverstest.Fake{DriverName: "flux-preview", Caps: drivers.Capabilities{Health: true, Preview: true}},
		&driverstest.Fake{DriverName: "plain"},
		&driverstest.Fake{DriverName: "github-releases", Caps: drivers.Capabilities{Versions: true}},
		&stepper{Fake: driverstest.Fake{DriverName: "flagd", Caps: drivers.Capabilities{Rollback: true, Progressive: true, Health: true}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const goodreadsStages = `
e2e: {command: mise run e2e}
stages:
  - name: preview
    driver: flux-preview
    url: http://goodreads-previews.stages.svc.cluster.local/pr-{changeRequest}
    verify: e2e-suite
  - name: staging
    driver: flux
    url: https://goodreads-stg.example.ts.net/
    verify: e2e-suite
    rollback: true
    config: {repo: misarescu/Goodreads-CD, path: staging}
  - name: prod
    driver: flux
    gate: human
    url: https://goodreads.example.ts.net
    verify: e2e-suite
`

// M7, D113: a project declares its stages in .factory/config.yaml.
func TestParseProjectStages(t *testing.T) {
	p, err := ParseProject([]byte(goodreadsStages), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Stages) != 3 {
		t.Fatalf("stages = %+v", p.Stages)
	}
	preview, staging, prod := p.Stages[0], p.Stages[1], p.Stages[2]
	if string(preview.Config) != "{}" || preview.Rollback != nil {
		t.Errorf("preview = %+v, want an empty config and no rollback setting", preview)
	}
	if string(staging.Config) != `{"path":"staging","repo":"misarescu/Goodreads-CD"}` || staging.Rollback == nil || !*staging.Rollback {
		t.Errorf("staging = %+v (config %s)", staging, staging.Config)
	}
	if prod.Gate != GateHuman || !prod.Verify.IsE2ESuite() || prod.URL != "https://goodreads.example.ts.net" {
		t.Errorf("prod = %+v", prod)
	}
	// M7, D126: a preview stage's url names the change request.
	if got := preview.URLFor(152); got != "http://goodreads-previews.stages.svc.cluster.local/pr-152" {
		t.Errorf("preview.URLFor(152) = %q", got)
	}
	if got := staging.URLFor(152); got != staging.URL {
		t.Errorf("staging.URLFor(152) = %q, want its url", got)
	}
	if err := ValidateStages(t.Context(), p.Stages, testDrivers(t)); err != nil {
		t.Errorf("ValidateStages = %v", err)
	}

	ds := testDrivers(t)
	if s, ok := PreviewStage(p.Stages, ds); !ok || s.Name != "preview" {
		t.Errorf("PreviewStage = %+v, %v", s, ok)
	}
	var names []string
	for _, s := range ReleaseStages(p.Stages, ds) {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "staging,prod" {
		t.Errorf("ReleaseStages = %v, want staging, prod", names)
	}
	if _, ok := PreviewStage(p.Stages[1:], ds); ok {
		t.Error("PreviewStage found one among release stages")
	}
}

func TestParseProjectRejectsStages(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"bad name", "stages: [{name: Staging, driver: flux}]", `name "Staging"`},
		{"duplicate name", "stages: [{name: stg, driver: flux}, {name: stg, driver: flux}]", "duplicate stage name"},
		{"no driver", "stages: [{name: stg}]", `driver ""`},
		{"config not an object", "stages: [{name: stg, driver: flux, config: [a]}]", "config must be a JSON object"},
		{"unknown field", "stages: [{name: stg, driver: flux, channel: beta}]", "channel"},
		{"verify unknown", "stages: [{name: stg, driver: flux, verify: smoke-tests, url: 'https://x'}]", `verify "smoke-tests"`},
		{"verify without url", "stages: [{name: stg, driver: flux, verify: e2e-suite}]", "needs the stage's url"},
		{"gate unknown", "stages: [{name: stg, driver: flux, gate: agent}]", `gate "agent"`},
		{"url scheme", "stages: [{name: stg, driver: flux, url: 'ftp://x'}]", "http or https"},
		{"url relative", "stages: [{name: stg, driver: flux, url: '/stg'}]", "http or https"},
		{"url credentials", "stages: [{name: stg, driver: flux, url: 'https://u:p@x'}]", "credentials"},
		{"url query", "stages: [{name: stg, driver: flux, url: 'https://x/?a=1'}]", "query"},
		{"too many", "stages: [" + strings.Repeat("{name: s, driver: flux},", MaxStages) + "{name: last, driver: flux}]", "at most 10"},
		{"readyTimeout not a duration", "stages: [{name: pr, driver: flux-preview, readyTimeout: soon}]", `readyTimeout "soon"`},
		{"readyTimeout too short", "stages: [{name: pr, driver: flux-preview, readyTimeout: 30s}]", "from 1m0s to 25m0s"},
		{"readyTimeout too long", "stages: [{name: pr, driver: flux-preview, readyTimeout: 30m}]", "from 1m0s to 25m0s"},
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

// FR-RL-3: capability mismatches are rejected when the config is checked.
func TestValidateStagesRejects(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"unknown driver", "stages: [{name: stg, driver: argocd}]", `unknown release driver "argocd"`},
		{"rollback required", "stages: [{name: stg, driver: plain, rollback: true}]", "cannot roll back"},
		{"verify needs health", "e2e: {command: x}\nstages: [{name: stg, driver: plain, verify: e2e-suite, url: 'https://x'}]", "health"},
		{"driver rejects config", "stages: [{name: stg, driver: flux, config: {token: x}}]", "token is not allowed"},
		{"two previews", "stages: [{name: a, driver: flux-preview}, {name: b, driver: flux-preview}]", "at most one preview stage"},
		{"preview after release", "stages: [{name: stg, driver: flux}, {name: pr, driver: flux-preview}]", "comes before the release stages"},
		{"preview gate", "stages: [{name: pr, driver: flux-preview, gate: human}]", "a preview stage has no gate"},
		{"change request in a release url", "stages: [{name: stg, driver: flux, url: 'https://x/pr-{changeRequest}'}]", "only a preview stage's url names {changeRequest}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := ParseProject([]byte(tt.yaml), 0)
			if err != nil {
				t.Fatalf("ParseProject: %v", err)
			}
			err = ValidateStages(t.Context(), p.Stages, testDrivers(t))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ValidateStages = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// Rolling back stays optional: unset rolls back when the driver can, false never.
func TestValidateStagesRollbackOptional(t *testing.T) {
	p, err := ParseProject([]byte("stages: [{name: a, driver: plain}, {name: b, driver: plain, rollback: false}]"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateStages(t.Context(), p.Stages, testDrivers(t)); err != nil {
		t.Errorf("ValidateStages = %v", err)
	}
}

// M7.1, D131: a stage may wait longer than the platform's default for its
// deployment to run; without readyTimeout it sets nothing.
func TestStageReadyTimeout(t *testing.T) {
	p, err := ParseProject([]byte("stages: [{name: pr, driver: flux-preview, readyTimeout: 20m}, {name: stg, driver: flux}]"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Stages[0].ReadyWithin(); got != 20*time.Minute {
		t.Errorf("ReadyWithin = %s, want 20m", got)
	}
	if got := p.Stages[1].ReadyWithin(); got != 0 {
		t.Errorf("ReadyWithin without readyTimeout = %s, want 0", got)
	}
}

func TestParseProjectNoStages(t *testing.T) {
	p, err := ParseProject([]byte("workflow: default-build\n"), 0)
	if err != nil || p.Stages != nil {
		t.Fatalf("ParseProject = %+v, %v; want no stages", p.Stages, err)
	}
	if err := ValidateStages(t.Context(), nil, testDrivers(t)); err != nil {
		t.Errorf("ValidateStages(nil) = %v", err)
	}
}

const rolloutStages = `
stages:
  - name: staging
    driver: flux
    url: https://stg.example.ts.net
    flags: {driver: flagd, config: {repo: o/cd}}
  - name: prod
    driver: flux
    gate: human
  - name: rollout
    driver: flagd
    config: {internal: {in: [{var: email}, [a@b.c]]}}
    steps:
      - {name: internal}
      - {name: test-pool, gate: none}
      - {name: percentage, percentage: 10, gate: human}
      - {name: percentage, percentage: 50}
      - {name: full}
`

// M13, D160: a progressive stage has rollout steps, and a stage publishes its
// flags to a flag file through a progressive driver.
func TestParseProjectRolloutStage(t *testing.T) {
	p, err := ParseProject([]byte(rolloutStages), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateStages(t.Context(), p.Stages, testDrivers(t)); err != nil {
		t.Fatalf("ValidateStages = %v", err)
	}
	staging, rollout := p.Stages[0], p.Stages[2]
	if staging.Flags == nil || staging.Flags.Driver != "flagd" || string(staging.Flags.Config) != `{"repo":"o/cd"}` {
		t.Errorf("staging flags = %+v", staging.Flags)
	}
	want := []RolloutStep{{Name: "internal"}, {Name: "test-pool", Gate: "none"}, {Name: "percentage", Percentage: 10, Gate: "human"}, {Name: "percentage", Percentage: 50}, {Name: "full"}}
	if !slices.Equal(rollout.Steps, want) {
		t.Errorf("steps = %+v, want %+v", rollout.Steps, want)
	}
	approvals := []bool{}
	for _, st := range rollout.Steps {
		approvals = append(approvals, st.Approval())
	}
	if !slices.Equal(approvals, []bool{true, false, true, true, true}) {
		t.Errorf("approvals = %v, want a person for every step but the one with gate none", approvals)
	}
	if got := rollout.RolloutSteps()[2]; got.Name != "percentage" || got.Percentage != 10 {
		t.Errorf("RolloutSteps()[2] = %+v", got)
	}
}

// M13, D161: a progressive stage needs the project to have turned flags on.
func TestValidateProjectStagesNeedFlags(t *testing.T) {
	check := func(yaml string) error {
		p, err := ParseProject([]byte(yaml), 0)
		if err != nil {
			t.Fatal(err)
		}
		return ValidateProjectStages(t.Context(), p, testDrivers(t))
	}
	err := check(rolloutStages)
	if err == nil || !strings.Contains(err.Error(), "stages.rollout: a progressive stage rolls feature flags out, so the project needs flags.enabled: true") {
		t.Errorf("progressive stage without flags.enabled = %v", err)
	}
	if err := check("flags: {enabled: true}\n" + rolloutStages); err != nil {
		t.Errorf("progressive stage with flags.enabled = %v", err)
	}
	if err := check(goodreadsStages); err != nil {
		t.Errorf("stages without a progressive one, flags off = %v", err)
	}
	if err := check("stages: [{name: r, driver: flagd}]"); err == nil || !strings.Contains(err.Error(), "needs steps") {
		t.Errorf("the stage checks still run first = %v", err)
	}
}

func TestParseProjectRejectsSteps(t *testing.T) {
	step := func(steps string) string { return "stages: [{name: r, driver: flagd, steps: " + steps + "}]" }
	tests := []struct{ name, yaml, want string }{
		{"unknown step", step("[{name: half}, {name: full}]"), `name "half"`},
		{"full is not last", step("[{name: full}, {name: internal}]"), "out of order"},
		{"no full", step("[{name: internal}]"), "the last step must be full"},
		{"internal after test-pool", step("[{name: test-pool}, {name: internal}, {name: full}]"), "out of order"},
		{"internal twice", step("[{name: internal}, {name: internal}, {name: full}]"), "out of order"},
		{"percentages fall", step("[{name: percentage, percentage: 50}, {name: percentage, percentage: 10}, {name: full}]"), "does not rise above 50"},
		{"percentage repeated", step("[{name: percentage, percentage: 10}, {name: percentage, percentage: 10}, {name: full}]"), "does not rise above 10"},
		{"percentage missing", step("[{name: percentage}, {name: full}]"), "percentage 0 must be from 1 to 99"},
		{"percentage 100", step("[{name: percentage, percentage: 100}, {name: full}]"), "percentage 100 must be from 1 to 99"},
		{"percentage on internal", step("[{name: internal, percentage: 5}, {name: full}]"), "only a percentage step has a percentage"},
		{"gate unknown", step("[{name: internal, gate: agent}, {name: full}]"), `gate "agent"`},
		{"too many", step("[" + strings.Repeat("{name: percentage, percentage: 1},", MaxSteps) + "{name: full}]"), "at most 12"},
		{"flags without a driver", "stages: [{name: s, driver: flux, flags: {}}]", `flags.driver ""`},
		{"flags config not an object", "stages: [{name: s, driver: flux, flags: {driver: flagd, config: [a]}}]", "flags.config must be a JSON object"},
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

func TestValidateStagesRejectsRollout(t *testing.T) {
	full := "steps: [{name: full}]"
	tests := []struct{ name, yaml, want string }{
		{"steps on a driver that is not progressive", "stages: [{name: s, driver: flux, steps: [{name: full}]}]", "steps need a progressive driver"},
		{"progressive stage without steps", "stages: [{name: r, driver: flagd}]", "needs steps"},
		{"progressive stage not last", "stages: [{name: r, driver: flagd, " + full + "}, {name: s, driver: flux}]", "the progressive stage comes last"},
		{"two progressive stages", "stages: [{name: a, driver: flagd, " + full + "}, {name: b, driver: flagd, " + full + "}]", "at most one progressive stage"},
		{"progressive stage with verify", "e2e: {command: x}\nstages: [{name: r, driver: flagd, url: 'https://x', verify: e2e-suite, " + full + "}]", "has no verify"},
		{"driver cannot check the steps", "stages: [{name: r, driver: flagd, steps: [{name: internal}, {name: full}]}]", "step internal needs the internal rule"},
		{"flags driver unknown", "stages: [{name: s, driver: flux, flags: {driver: unleash}}]", `unknown release driver "unleash"`},
		{"flags driver not progressive", "stages: [{name: s, driver: flux, flags: {driver: flux}}]", "cannot roll out progressively"},
		{"flags on the progressive stage", "stages: [{name: r, driver: flagd, " + full + ", flags: {driver: flagd}}]", "has no flags of its own"},
		{"flags driver rejects its config", "stages: [{name: s, driver: flux, flags: {driver: flux, config: {token: x}}}]", "token is not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := ParseProject([]byte(tt.yaml), 0)
			if err != nil {
				t.Fatalf("ParseProject: %v", err)
			}
			err = ValidateStages(t.Context(), p.Stages, testDrivers(t))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ValidateStages = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// M17: a rollout step is named in its run by its name, and a percentage step
// by its percentage too; the factory-driver tools use the same names.
func TestRolloutStepID(t *testing.T) {
	for step, want := range map[RolloutStep]string{
		{Name: StepInternal}:                   "internal",
		{Name: StepTestPool}:                   "test-pool",
		{Name: StepPercentage, Percentage: 25}: "percentage-25",
		{Name: StepFull}:                       "full",
	} {
		if got := step.ID(); got != want {
			t.Errorf("%+v.ID() = %q, want %q", step, got, want)
		}
	}
}

// M20, D242: a stage verifies with the string e2e-suite (the suite e2e) or {suite: name}.
func TestStageVerifySuiteM20(t *testing.T) {
	const suites = "e2e: {command: mise run e2e}\nchecks:\n  api:e2e: {run: bru run, phases: []}\n  unit: {run: go test ./...}\n"
	stage := func(verify string) string {
		return suites + "stages: [{name: stg, driver: flux, url: 'https://stg', verify: " + verify + "}]\n"
	}
	t.Run("the legacy string is the suite e2e", func(t *testing.T) {
		p, err := ParseProject([]byte("e2e: {command: mise run e2e}\nstages: [{name: stg, driver: flux, url: 'https://stg', verify: e2e-suite}]\n"), 0)
		if err != nil {
			t.Fatal(err)
		}
		v := p.Stages[0].Verify
		if !v.Set() || !v.IsE2ESuite() || v.Suite != "e2e" || v.String() != VerifyE2ESuite {
			t.Errorf("verify = %+v", v)
		}
	})
	t.Run("an object names a suite", func(t *testing.T) {
		p, err := ParseProject([]byte(stage("{suite: 'api:e2e'}")), 0)
		if err != nil {
			t.Fatal(err)
		}
		v := p.Stages[0].Verify
		if v.Suite != "api:e2e" || v.IsE2ESuite() || v.String() != "suite:api:e2e" {
			t.Errorf("verify = %+v", v)
		}
	})
	t.Run("{suite: e2e} is the legacy string", func(t *testing.T) {
		p, err := ParseProject([]byte("e2e: {command: x}\nstages: [{name: stg, driver: flux, url: 'https://stg', verify: {suite: e2e}}]\n"), 0)
		if err != nil {
			t.Fatal(err)
		}
		if v := p.Stages[0].Verify; !v.IsE2ESuite() || v.String() != VerifyE2ESuite {
			t.Errorf("verify = %+v", v)
		}
	})
	t.Run("a stage without verify does not verify", func(t *testing.T) {
		p, err := ParseProject([]byte("stages: [{name: stg, driver: flux}]\n"), 0)
		if err != nil {
			t.Fatal(err)
		}
		if v := p.Stages[0].Verify; v.Set() || v.String() != "" {
			t.Errorf("verify = %+v", v)
		}
	})
	t.Run("the suite must exist", func(t *testing.T) {
		_, err := ParseProject([]byte(stage("{suite: ghost}")), 0)
		if err == nil || !strings.Contains(err.Error(), `verify suite "ghost" is not a suite of the project`) || !strings.Contains(err.Error(), "api:e2e") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a suite that runs in both phases verifies too", func(t *testing.T) {
		if _, err := ParseProject([]byte(stage("{suite: unit}")), 0); err != nil {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("the stage needs its url", func(t *testing.T) {
		_, err := ParseProject([]byte(suites+"stages: [{name: stg, driver: flux, verify: {suite: unit}}]\n"), 0)
		if err == nil || !strings.Contains(err.Error(), "verify suite unit needs the stage's url") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a bad name or extra key is refused", func(t *testing.T) {
		for _, v := range []string{"{suite: 'No Way'}", "{suite: unit, run: x}", "{}", "[unit]", "true"} {
			if _, err := ParseProject([]byte(stage(v)), 0); err == nil {
				t.Errorf("verify: %s was accepted", v)
			}
		}
	})
	t.Run("a driver without health cannot verify with any suite", func(t *testing.T) {
		p, err := ParseProject([]byte(stage("{suite: unit}")), 0)
		if err != nil {
			t.Fatal(err)
		}
		p.Stages[0].Driver = "plain"
		if err := ValidateStages(t.Context(), p.Stages, testDrivers(t)); err == nil || !strings.Contains(err.Error(), "health") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("JSON keeps the legacy form", func(t *testing.T) {
		for _, tt := range []struct {
			v    StageVerify
			want string
		}{
			{StageVerify{}, `""`},
			{StageVerify{Suite: "e2e"}, `"e2e-suite"`},
			{StageVerify{Suite: "api:e2e"}, `{"suite":"api:e2e"}`},
		} {
			raw, err := json.Marshal(tt.v)
			if err != nil || string(raw) != tt.want {
				t.Errorf("Marshal(%+v) = %s, %v, want %s", tt.v, raw, err, tt.want)
			}
			var back StageVerify
			if err := json.Unmarshal(raw, &back); err != nil || back != tt.v {
				t.Errorf("Unmarshal(%s) = %+v, %v", raw, back, err)
			}
		}
		raw, _ := json.Marshal(Stage{Name: "s", Driver: "flux"})
		if strings.Contains(string(raw), "verify") {
			t.Errorf("a stage that does not verify writes verify: %s", raw)
		}
		raw, _ = json.Marshal(Stage{Name: "s", Driver: "flux", Verify: StageVerify{Suite: "e2e"}})
		if !strings.Contains(string(raw), `"verify":"e2e-suite"`) {
			t.Errorf("an e2e stage = %s: recorded histories carry the string", raw)
		}
	})
}

// M20, D244: the verification kind a release snapshot and a verify request
// carry: the suite e2e keeps the form histories recorded; another suite is a
// kind and a name.
func TestStageVerifyKind(t *testing.T) {
	for _, tt := range []struct {
		verify      StageVerify
		kind, suite string
	}{
		{StageVerify{}, "", ""},
		{StageVerify{Suite: "e2e"}, VerifyE2ESuite, ""},
		{StageVerify{Suite: "api:e2e"}, VerifyNamedSuite, "api:e2e"},
	} {
		if kind, suite := tt.verify.Kind(); kind != tt.kind || suite != tt.suite {
			t.Errorf("%+v.Kind() = %q, %q; want %q, %q", tt.verify, kind, suite, tt.kind, tt.suite)
		}
	}
}
