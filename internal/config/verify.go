package config

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// Verify configures a project's Verify runs (M20, D217, D246): an agent drives
// a deployed stage like a user, records evidence and files bugs. It is read
// from `.factory/config.yaml` at the base branch head, so a change takes effect
// once it merges; `.factory/**` is a protected path.
type Verify struct {
	// Image is the image the verify agent's pod runs; the zero value is the
	// platform's verifier image.
	Image VerifyImage `json:"image,omitzero"`
	// Maintain says when the feature map is checked against the code
	// (verify-maintain, D251).
	Maintain VerifyMaintain `json:"maintain,omitzero"`
	// Targets are the deployed things a Verify run drives.
	Targets []VerifyTarget `json:"targets,omitempty"`
}

// VerifyImage chooses the verify agent's image. At most one field is set.
type VerifyImage struct {
	// Setup is a script in the repository (for example
	// .factory/verify/setup.sh) run in a layer appended to the platform's
	// verifier image.
	Setup string `json:"setup,omitempty"`
	// Ref is an external image, pinned by digest (name@sha256:...).
	Ref string `json:"ref,omitempty"`
}

// VerifyMaintain schedules verify-maintain.
type VerifyMaintain struct {
	// Schedule is a five-field cron expression in UTC. Unset means weekly
	// (DefaultMaintainSchedule); an empty string turns maintenance off.
	Schedule *string `json:"schedule,omitempty"`
}

// VerifyTarget is one deployed thing to verify.
type VerifyTarget struct {
	// Name identifies the target in the UI, the API and credentials: a
	// lowercase slug, unique in the project.
	Name string `json:"name"`
	// Stage is the stage whose URL is the target; Name when empty.
	Stage string `json:"stage,omitempty"`
	// URL is an explicit address, used instead of the stage's.
	URL string `json:"url,omitempty"`
	// Schedule is a five-field cron expression in UTC; empty means never on
	// a schedule.
	Schedule string `json:"schedule,omitempty"`
	// AfterRelease starts a run once a release passed the stage.
	AfterRelease bool `json:"afterRelease,omitempty"`
	// OnDemand lets a person start a run; true when unset.
	OnDemand *bool `json:"onDemand,omitempty"`
	// BudgetUSD caps a run's model spend; zero means the verifier role's
	// default (DefaultVerifyBudgetUSD).
	BudgetUSD float64 `json:"budgetUSD,omitempty"`
}

const (
	// DefaultVerifyBudgetUSD is a Verify run's budget when neither the target
	// nor the role says otherwise; roles/verifier.yaml carries the same figure.
	DefaultVerifyBudgetUSD = 3
	// MaxVerifyBudgetUSD bounds a target's budget: a typo does not become a
	// run that may spend thousands.
	MaxVerifyBudgetUSD = 1000
	// MaxVerifyTargets bounds a project's targets.
	MaxVerifyTargets = 10
	// DefaultMaintainSchedule is verify-maintain's schedule when none is set:
	// Mondays at 06:00 UTC.
	DefaultMaintainSchedule = "0 6 * * 1"
	// VerifyMapDir is where a repository keeps its feature map (D251).
	VerifyMapDir = ".factory/verify"
)

var (
	// verifyTargetRE is the form of a target's name: the same slug as a stage.
	verifyTargetRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	// verifyImageRefRE is an image reference pinned by digest.
	verifyImageRefRE = regexp.MustCompile(`^[a-z0-9]+([._/:@-][a-zA-Z0-9_.-]+)*@sha256:[0-9a-f]{64}$`)
)

// ValidVerifyTargetName reports whether s can name a target; credentials are
// stored per target name.
func ValidVerifyTargetName(s string) bool {
	return verifyTargetRE.MatchString(s) && len(s) <= maxIdentifierLength
}

// Configured reports whether the project declares any target.
func (v Verify) Configured() bool { return len(v.Targets) > 0 }

// Target finds a target by name.
func (v Verify) Target(name string) (VerifyTarget, bool) {
	i := slices.IndexFunc(v.Targets, func(t VerifyTarget) bool { return t.Name == name })
	if i < 0 {
		return VerifyTarget{}, false
	}
	return v.Targets[i], true
}

// MaintainSchedule is the cron expression verify-maintain follows, "" when
// maintenance is off.
func (v Verify) MaintainSchedule() string {
	if v.Maintain.Schedule == nil {
		return DefaultMaintainSchedule
	}
	return *v.Maintain.Schedule
}

// StageName is the stage the target belongs to.
func (t VerifyTarget) StageName() string { return cmp.Or(t.Stage, t.Name) }

// OnDemandAllowed reports whether a person may start a run of the target.
func (t VerifyTarget) OnDemandAllowed() bool { return t.OnDemand == nil || *t.OnDemand }

// BaseURL is the address the run drives: the target's own url, else its
// stage's. It is empty when neither is known; a validated project has one.
func (t VerifyTarget) BaseURL(stages []Stage) string {
	if t.URL != "" {
		return t.URL
	}
	i := slices.IndexFunc(stages, func(s Stage) bool { return s.Name == t.StageName() })
	if i < 0 {
		return ""
	}
	return stages[i].URL
}

func (v Verify) validate(stages []Stage) []error {
	var errs []error
	switch im := v.Image; {
	case im.Setup != "" && im.Ref != "":
		errs = append(errs, errors.New("verify.image: setup and ref are exclusive"))
	case im.Setup != "":
		if !fs.ValidPath(im.Setup) || im.Setup == "." || strings.HasPrefix(im.Setup, "/") {
			errs = append(errs, fmt.Errorf("verify.image.setup: %q must be a path inside the repository", im.Setup))
		}
	case im.Ref != "":
		if !verifyImageRefRE.MatchString(im.Ref) {
			errs = append(errs, fmt.Errorf("verify.image.ref: %q must be an image reference pinned by digest (name@sha256:<64 hex>)", im.Ref))
		}
	}
	if v.Maintain.Schedule != nil && *v.Maintain.Schedule != "" {
		if _, err := ParseSchedule(*v.Maintain.Schedule); err != nil {
			errs = append(errs, fmt.Errorf("verify.maintain.schedule: %w", err))
		}
	}
	if len(v.Targets) > MaxVerifyTargets {
		errs = append(errs, fmt.Errorf("verify.targets: %d declared, at most %d", len(v.Targets), MaxVerifyTargets))
	}
	seen := map[string]bool{}
	for i, t := range v.Targets {
		at := fmt.Sprintf("verify.targets[%d]", i)
		if !ValidVerifyTargetName(t.Name) {
			errs = append(errs, fmt.Errorf("%s: name %q must be lowercase letters, digits and dashes, at most %d characters", at, t.Name, maxIdentifierLength))
		} else {
			at = "verify.targets." + t.Name
			if seen[t.Name] {
				errs = append(errs, fmt.Errorf("%s: duplicate target name", at))
			}
			seen[t.Name] = true
		}
		errs = append(errs, t.validate(at, stages)...)
	}
	return errs
}

func (t VerifyTarget) validate(at string, stages []Stage) []error {
	var errs []error
	if t.Stage != "" && !identifierRE.MatchString(t.Stage) {
		errs = append(errs, fmt.Errorf("%s: stage %q is not a stage name", at, t.Stage))
	}
	stageIdx := slices.IndexFunc(stages, func(s Stage) bool { return s.Name == t.StageName() })
	switch {
	case t.URL != "":
		if err := validateStageURL(t.URL); err != nil {
			errs = append(errs, fmt.Errorf("%s: url: %w", at, err))
		}
	case stageIdx < 0:
		errs = append(errs, fmt.Errorf("%s: stage %q is not one of the project's stages and no url is given", at, t.StageName()))
	case stages[stageIdx].URL == "":
		errs = append(errs, fmt.Errorf("%s: stage %q has no url; give the stage a url or the target one", at, t.StageName()))
	case strings.Contains(stages[stageIdx].URL, ChangeRequestPlaceholder):
		errs = append(errs, fmt.Errorf("%s: stage %q serves a preview per change request, which a target cannot name; give the target a url", at, t.StageName()))
	}
	if t.AfterRelease && stageIdx < 0 {
		errs = append(errs, fmt.Errorf("%s: afterRelease needs stage %q to be one of the project's stages", at, t.StageName()))
	}
	if t.Schedule != "" {
		if _, err := ParseSchedule(t.Schedule); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", at, err))
		}
	}
	if !t.AfterRelease && t.Schedule == "" && !t.OnDemandAllowed() {
		errs = append(errs, fmt.Errorf("%s: no schedule, afterRelease or onDemand, so nothing would ever start a run", at))
	}
	if t.BudgetUSD < 0 || t.BudgetUSD > MaxVerifyBudgetUSD {
		errs = append(errs, fmt.Errorf("%s: budgetUSD %v must be between 0 (the role's default) and %d", at, t.BudgetUSD, MaxVerifyBudgetUSD))
	}
	return errs
}
