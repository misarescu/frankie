package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/drivers"
)

// MaxStages caps the stages a project declares.
const MaxStages = 10

// Stage verifications (D113). e2e-suite runs the project's end-to-end suite
// against the stage's URL; it is `verify: {suite: e2e}` written the old way.
const VerifyE2ESuite = "e2e-suite"

// StageVerify is how a deployment is checked once the stage runs it (D113,
// D242): the zero value does not check; Suite names the suite of the project's
// effective suites (Project.Suites) that runs against the stage's URL. In the
// file it is the string "e2e-suite", which means the suite e2e, or {suite:
// <name>}.
type StageVerify struct {
	Suite string
}

// Set reports whether the stage verifies.
func (v StageVerify) Set() bool { return v.Suite != "" }

// IsZero is Set's opposite, for encoding/json's omitzero.
func (v StageVerify) IsZero() bool { return v.Suite == "" }

// IsE2ESuite reports whether the stage verifies with the suite e2e, however the
// file wrote it.
func (v StageVerify) IsE2ESuite() bool { return v.Suite == SuiteE2E }

// String is the verification kind the activities carry (VerifyRequest.Kind):
// VerifyE2ESuite for the suite e2e, "suite:<name>" for another, "" for none.
func (v StageVerify) String() string {
	switch v.Suite {
	case "":
		return ""
	case SuiteE2E:
		return VerifyE2ESuite
	}
	return "suite:" + v.Suite
}

// VerifyNamedSuite is the verification kind of a suite other than e2e (D244):
// the activities carry it with the suite's name, not a "suite:<name>" string.
const VerifyNamedSuite = "suite"

// Kind is the verification as a release's stage snapshot and a verify request
// carry it (D244): "" for none, VerifyE2ESuite for the suite e2e, which keeps
// the form recorded histories hold, else VerifyNamedSuite with the suite's name.
func (v StageVerify) Kind() (kind, suite string) {
	switch v.Suite {
	case "":
		return "", ""
	case SuiteE2E:
		return VerifyE2ESuite, ""
	}
	return VerifyNamedSuite, v.Suite
}

func (v StageVerify) display() string {
	if v.IsE2ESuite() {
		return VerifyE2ESuite
	}
	return "suite " + v.Suite
}

// UnmarshalJSON accepts "e2e-suite" or the strict object {suite: <name>}.
func (v *StageVerify) UnmarshalJSON(b []byte) error {
	var short *string
	if err := json.Unmarshal(b, &short); err == nil {
		switch {
		case short == nil || *short == "":
			*v = StageVerify{}
		case *short == VerifyE2ESuite:
			*v = StageVerify{Suite: SuiteE2E}
		default:
			return fmt.Errorf("verify %q must be %q or {suite: <name>}", *short, VerifyE2ESuite)
		}
		return nil
	}
	var obj struct {
		Suite string `json:"suite"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if !suiteNameRE.MatchString(obj.Suite) {
		return fmt.Errorf("verify.suite: %q is not a suite name", obj.Suite)
	}
	*v = StageVerify(obj)
	return nil
}

// MarshalJSON writes what a snapshot of an older control plane wrote for the
// suite e2e, so a recorded history replays: the string "e2e-suite".
func (v StageVerify) MarshalJSON() ([]byte, error) {
	switch v.Suite {
	case "":
		return []byte(`""`), nil
	case SuiteE2E:
		return json.Marshal(VerifyE2ESuite)
	}
	return json.Marshal(struct {
		Suite string `json:"suite"`
	}{v.Suite})
}

// ChangeRequestPlaceholder in a preview stage's URL is the number of the
// change request whose preview it is (D126).
const ChangeRequestPlaceholder = "{changeRequest}"

// Stage gates. human waits for a person's approval before the stage deploys.
const GateHuman = "human"

// Rollout step names (D160): who a feature flag is open to, in the order a
// rollout moves through them. A progressive stage's steps are these.
const (
	StepInternal   = "internal"
	StepTestPool   = "test-pool"
	StepPercentage = "percentage"
	StepFull       = "full"
)

// StepGateNone is a rollout step's gate that needs no person; any other step
// waits for a person's approval (GateHuman).
const StepGateNone = "none"

// MaxSteps caps the steps of a rollout.
const MaxSteps = 12

// A stage's readyTimeout is between these (D131): the wait for a stage to run
// a deployment is an Activity that Temporal stops after 30 minutes.
const (
	MinReadyTimeout = time.Minute
	MaxReadyTimeout = 25 * time.Minute
)

// Stage is one stage a release (or, with a preview driver, a change request)
// moves through (docs/spec/06-delivery.md, D113). Stages are the project's
// configuration, in order.
type Stage struct {
	Name   string `json:"name"`
	Driver string `json:"driver"`
	// Config is the driver's configuration, a JSON object the driver checks
	// (ValidateStages); `{}` when the stage gives none.
	Config json.RawMessage `json:"config,omitempty"`
	// URL is where the stage serves the project, which verification runs
	// against, e.g. https://goodreads-stg.example.ts.net.
	URL string `json:"url,omitempty"`
	// Verify is how a deployment is checked once the stage runs it: not at
	// all, or with a suite of the project (D242).
	Verify StageVerify `json:"verify,omitzero"`
	// Gate is "" or GateHuman: a person approves before the stage deploys.
	Gate string `json:"gate,omitempty"`
	// Rollback: true requires rolling a failed deployment back, so the
	// driver must support it; false never rolls back; unset rolls back when
	// the driver can (FR-RL-2).
	Rollback *bool `json:"rollback,omitempty"`
	// ReadyTimeout bounds waiting for the stage to run a deployment, as a Go
	// duration ("20m"), from MinReadyTimeout to MaxReadyTimeout; empty: the
	// platform's default (D131). A preview of the factory needs longer than an
	// app's, since it may wait for a node.
	ReadyTimeout string `json:"readyTimeout,omitempty"`
	// Steps are the rollout steps of a progressive stage (D160), in order:
	// internal, test-pool, percentages from lowest to highest, then full.
	// Required on a progressive stage, refused elsewhere.
	Steps []RolloutStep `json:"steps,omitempty"`
	// Flags is the progressive driver that publishes a release's flags to the
	// flag file the stage's own app reads (D160), for a stage that is not
	// itself the rollout.
	Flags *StageFlags `json:"flags,omitempty"`
	// Preview configures the preview environments of the stage's driver (M20.1,
	// D260): their lifetime, how many run at once and which repositories they
	// deploy. Only a preview stage has it.
	Preview *StagePreview `json:"preview,omitempty"`
}

// RolloutStep is one step of a progressive stage's rollout (D160).
type RolloutStep struct {
	// Name is StepInternal, StepTestPool, StepPercentage or StepFull.
	Name string `json:"name"`
	// Percentage is the share of users, 1 to 99, of a StepPercentage step.
	Percentage int `json:"percentage,omitempty"`
	// Gate is "" or GateHuman (a person approves before the step) or
	// StepGateNone.
	Gate string `json:"gate,omitempty"`
}

// StageFlags names a progressive driver and its config for a flag file.
type StageFlags struct {
	Driver string          `json:"driver"`
	Config json.RawMessage `json:"config,omitempty"`
}

// Approval reports whether a person approves the step before it moves a flag.
func (s RolloutStep) Approval() bool { return s.Gate != StepGateNone }

// ID names the step in its rollout run: internal, test-pool, percentage-25, full.
func (s RolloutStep) ID() string {
	if s.Name == StepPercentage {
		return fmt.Sprintf("%s-%d", s.Name, s.Percentage)
	}
	return s.Name
}

// RolloutSteps is the stage's steps as the driver contract names them.
func (s Stage) RolloutSteps() []drivers.RolloutStep {
	out := make([]drivers.RolloutStep, 0, len(s.Steps))
	for _, st := range s.Steps {
		out = append(out, drivers.RolloutStep{Name: st.Name, Percentage: st.Percentage})
	}
	return out
}

// ReadyWithin is the stage's readyTimeout, zero when it sets none.
func (s Stage) ReadyWithin() time.Duration {
	d, err := time.ParseDuration(s.ReadyTimeout)
	if err != nil {
		return 0
	}
	return d
}

// URLFor is the stage's URL for change request n's preview: the URL with
// ChangeRequestPlaceholder filled in.
func (s Stage) URLFor(n int) string {
	return strings.ReplaceAll(s.URL, ChangeRequestPlaceholder, strconv.Itoa(n))
}

// validateStages checks what needs no driver; it normalizes an absent config
// to `{}`.
func validateStages(stages []Stage) []error {
	var errs []error
	if len(stages) > MaxStages {
		errs = append(errs, fmt.Errorf("stages: %d declared, at most %d", len(stages), MaxStages))
	}
	seen := map[string]bool{}
	for i := range stages {
		s := &stages[i]
		at := fmt.Sprintf("stages[%d]", i)
		if !identifierRE.MatchString(s.Name) || len(s.Name) > maxIdentifierLength {
			errs = append(errs, fmt.Errorf("%s: name %q must be lowercase letters, digits and dashes, at most %d characters", at, s.Name, maxIdentifierLength))
		} else {
			at = fmt.Sprintf("stages.%s", s.Name)
		}
		if seen[s.Name] {
			errs = append(errs, fmt.Errorf("%s: duplicate stage name", at))
		}
		seen[s.Name] = true
		if !identifierRE.MatchString(s.Driver) || len(s.Driver) > maxIdentifierLength {
			errs = append(errs, fmt.Errorf("%s: driver %q is not a driver name", at, s.Driver))
		}
		if len(bytes.TrimSpace(s.Config)) == 0 || bytes.Equal(bytes.TrimSpace(s.Config), []byte("null")) {
			s.Config = json.RawMessage(`{}`)
		} else if err := drivers.ValidateObject(s.Config); err != nil {
			errs = append(errs, fmt.Errorf("%s: config %w", at, err))
		}
		if s.URL != "" {
			if err := validateStageURL(s.URLFor(1)); err != nil {
				errs = append(errs, fmt.Errorf("%s: url: %w", at, err))
			}
		}
		if s.Verify.Set() && s.URL == "" {
			errs = append(errs, fmt.Errorf("%s: verify %s needs the stage's url", at, s.Verify.display()))
		}
		if s.Gate != "" && s.Gate != GateHuman {
			errs = append(errs, fmt.Errorf("%s: gate %q must be %q or empty", at, s.Gate, GateHuman))
		}
		if s.ReadyTimeout != "" {
			if d, err := time.ParseDuration(s.ReadyTimeout); err != nil || d < MinReadyTimeout || d > MaxReadyTimeout {
				errs = append(errs, fmt.Errorf("%s: readyTimeout %q must be a duration from %s to %s", at, s.ReadyTimeout, MinReadyTimeout, MaxReadyTimeout))
			}
		}
		errs = append(errs, validateSteps(at, s.Steps)...)
		errs = append(errs, s.validatePreview(at)...)
		if s.Flags != nil {
			if !identifierRE.MatchString(s.Flags.Driver) || len(s.Flags.Driver) > maxIdentifierLength {
				errs = append(errs, fmt.Errorf("%s: flags.driver %q is not a driver name", at, s.Flags.Driver))
			}
			if len(bytes.TrimSpace(s.Flags.Config)) == 0 || bytes.Equal(bytes.TrimSpace(s.Flags.Config), []byte("null")) {
				s.Flags.Config = json.RawMessage(`{}`)
			} else if err := drivers.ValidateObject(s.Flags.Config); err != nil {
				errs = append(errs, fmt.Errorf("%s: flags.config %w", at, err))
			}
		}
	}
	return errs
}

// validateSteps checks a stage's rollout steps without its driver: known
// names, a percentage only on percentage steps, from 1 to 99 and rising, the
// order internal, test-pool, percentages, full, and full last.
func validateSteps(at string, steps []RolloutStep) []error {
	if len(steps) == 0 {
		return nil
	}
	var errs []error
	if len(steps) > MaxSteps {
		errs = append(errs, fmt.Errorf("%s: %d steps, at most %d", at, len(steps), MaxSteps))
	}
	rank := map[string]int{StepInternal: 1, StepTestPool: 2, StepPercentage: 3, StepFull: 4}
	prevRank, prevPct := 0, 0
	for i, st := range steps {
		sat := fmt.Sprintf("%s.steps[%d]", at, i)
		r, known := rank[st.Name]
		if !known {
			errs = append(errs, fmt.Errorf("%s: name %q must be %s, %s, %s or %s", sat, st.Name, StepInternal, StepTestPool, StepPercentage, StepFull))
			continue
		}
		if r < prevRank || (r == prevRank && st.Name != StepPercentage) {
			errs = append(errs, fmt.Errorf("%s: step %s is out of order: internal, test-pool, percentages (rising), full, each but percentage at most once", sat, st.Name))
		}
		if st.Name == StepPercentage {
			switch {
			case st.Percentage < 1 || st.Percentage > 99:
				errs = append(errs, fmt.Errorf("%s: percentage %d must be from 1 to 99", sat, st.Percentage))
			case st.Percentage <= prevPct:
				errs = append(errs, fmt.Errorf("%s: percentage %d does not rise above %d", sat, st.Percentage, prevPct))
			}
			prevPct = max(prevPct, st.Percentage)
		} else if st.Percentage != 0 {
			errs = append(errs, fmt.Errorf("%s: only a %s step has a percentage", sat, StepPercentage))
		}
		if st.Gate != "" && st.Gate != GateHuman && st.Gate != StepGateNone {
			errs = append(errs, fmt.Errorf("%s: gate %q must be %q, %q or empty", sat, st.Gate, GateHuman, StepGateNone))
		}
		prevRank = max(prevRank, r)
	}
	if steps[len(steps)-1].Name != StepFull {
		errs = append(errs, fmt.Errorf("%s: the last step must be %s", at, StepFull))
	}
	return errs
}

// validateStageURL accepts an absolute http(s) URL without credentials, query
// or fragment: verification appends its own paths.
func validateStageURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return err
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("%q must be http or https", raw)
	case u.Host == "":
		return fmt.Errorf("%q has no host", raw)
	case u.User != nil:
		return fmt.Errorf("%q must not carry credentials", raw)
	case u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("%q must not have a query or fragment", raw)
	}
	return nil
}

// StageDrivers looks up release drivers by name; *drivers.Registry is one.
type StageDrivers interface {
	Get(name string) (drivers.Driver, error)
}

// ValidateStages checks a project's stages against their drivers (FR-RL-3,
// D113): each driver exists and accepts the stage's config, a stage that
// requires rollback has a driver that can, a verified stage has a driver whose
// Status reflects the running target (else verification could run against
// the previous version), and a preview stage, at most one, comes before the
// release stages and has no gate. Stages come from a parsed Project.
func ValidateStages(ctx context.Context, stages []Stage, ds StageDrivers) error {
	var errs []error
	previews, progressive, releaseSeen := 0, 0, false
	for i, s := range stages {
		at := "stages." + s.Name
		d, err := ds.Get(s.Driver)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", at, err))
			continue
		}
		caps := d.Capabilities()
		need := drivers.Capabilities{Health: s.Verify.Set()}
		if s.Rollback != nil && *s.Rollback {
			need.Rollback = true
		}
		if missing := caps.Missing(need); len(missing) > 0 {
			errs = append(errs, fmt.Errorf("%s: driver %s cannot %s, which the stage needs", at, s.Driver, describeMissing(missing)))
		}
		if caps.Preview {
			previews++
			switch {
			case previews > 1:
				errs = append(errs, fmt.Errorf("%s: a project has at most one preview stage", at))
			case releaseSeen:
				errs = append(errs, fmt.Errorf("%s: the preview stage comes before the release stages", at))
			}
			if s.Gate != "" {
				errs = append(errs, fmt.Errorf("%s: a preview stage has no gate", at))
			}
		} else {
			releaseSeen = true
			if s.Preview != nil {
				errs = append(errs, fmt.Errorf("%s: preview: only a preview stage has a preview block, and driver %s does not deploy previews", at, s.Driver))
			}
			if strings.Contains(s.URL, ChangeRequestPlaceholder) {
				errs = append(errs, fmt.Errorf("%s: url: only a preview stage's url names %s", at, ChangeRequestPlaceholder))
			}
		}
		if caps.Progressive {
			progressive++
			switch {
			case progressive > 1:
				errs = append(errs, fmt.Errorf("%s: a project has at most one progressive stage", at))
			case i != len(stages)-1:
				errs = append(errs, fmt.Errorf("%s: the progressive stage comes last", at))
			}
			if s.Verify.Set() {
				errs = append(errs, fmt.Errorf("%s: a progressive stage deploys nothing to verify, so it has no verify", at))
			}
			if len(s.Steps) == 0 {
				errs = append(errs, fmt.Errorf("%s: a progressive stage needs steps", at))
			} else if err := drivers.ValidateSteps(d, s.Config, s.RolloutSteps()); err != nil {
				errs = append(errs, fmt.Errorf("%s: steps: %w", at, err))
			}
		} else if len(s.Steps) > 0 {
			errs = append(errs, fmt.Errorf("%s: steps need a progressive driver, and %s is not", at, s.Driver))
		}
		if err := d.ValidateConfig(ctx, s.Config); err != nil {
			errs = append(errs, fmt.Errorf("%s: config: %w", at, err))
		}
		if s.Flags != nil {
			errs = append(errs, validateStageFlags(ctx, at, s, caps, ds)...)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s: %w", ProjectConfigPath, err)
	}
	return nil
}

// ValidateProjectStages is ValidateStages plus what needs the rest of the
// project (D161): a progressive stage rolls feature flags out, so the project
// must have turned them on (flags.enabled), as a project that starts without
// them has issues with no flag to roll out.
func ValidateProjectStages(ctx context.Context, p Project, ds StageDrivers) error {
	if err := ValidateStages(ctx, p.Stages, ds); err != nil {
		return err
	}
	if p.Flags.Enabled {
		return nil
	}
	var errs []error
	for _, s := range p.Stages {
		if d, err := ds.Get(s.Driver); err == nil && d.Capabilities().Progressive {
			errs = append(errs, fmt.Errorf("stages.%s: a progressive stage rolls feature flags out, so the project needs flags.enabled: true", s.Name))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s: %w", ProjectConfigPath, err)
	}
	return nil
}

// validateStageFlags checks a stage's flags: a progressive flag driver that
// accepts its config, on a stage that is not itself the rollout.
func validateStageFlags(ctx context.Context, at string, s Stage, caps drivers.Capabilities, ds StageDrivers) []error {
	fd, err := ds.Get(s.Flags.Driver)
	if err != nil {
		return []error{fmt.Errorf("%s: flags: %w", at, err)}
	}
	var errs []error
	if !fd.Capabilities().Progressive {
		errs = append(errs, fmt.Errorf("%s: flags: driver %s cannot roll out progressively, which flags need", at, s.Flags.Driver))
	}
	if caps.Progressive {
		errs = append(errs, fmt.Errorf("%s: flags: a progressive stage is itself the rollout and has no flags of its own", at))
	}
	if err := fd.ValidateConfig(ctx, s.Flags.Config); err != nil {
		errs = append(errs, fmt.Errorf("%s: flags: config: %w", at, err))
	}
	return errs
}

func describeMissing(missing []string) string {
	words := map[string]string{
		"rollback":    "roll back",
		"progressive": "roll out progressively",
		"health":      "report whether the stage runs a deployment (health)",
		"preview":     "deploy previews",
	}
	out := make([]string, 0, len(missing))
	for _, m := range missing {
		out = append(out, words[m])
	}
	return strings.Join(out, " or ")
}

// PreviewStage returns the stage whose driver deploys previews, if any.
func PreviewStage(stages []Stage, ds StageDrivers) (Stage, bool) {
	for _, s := range stages {
		if d, err := ds.Get(s.Driver); err == nil && d.Capabilities().Preview {
			return s, true
		}
	}
	return Stage{}, false
}

// ReleaseStages returns the stages a release moves through, in order: all
// but the preview stage.
func ReleaseStages(stages []Stage, ds StageDrivers) []Stage {
	var out []Stage
	for _, s := range stages {
		if d, err := ds.Get(s.Driver); err == nil && d.Capabilities().Preview {
			continue
		}
		out = append(out, s)
	}
	return out
}
