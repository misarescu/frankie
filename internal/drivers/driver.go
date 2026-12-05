// Package drivers holds the release driver contract (docs/spec/06-delivery.md,
// D109, D112): the Go interface the release workflow's Activities call, the
// registry of the drivers a deployment has, and adapters to and from the gRPC
// service in proto/frankie/driver/v1, so a driver can later run out of process
// without changing the interface. Drivers run only in control-plane
// Activities, never in agent pods.
package drivers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// Errors a driver returns, which the gRPC adapters carry as status codes.
var (
	// ErrUnsupported: the driver lacks the capability the call needs.
	ErrUnsupported = errors.New("not supported by the driver")
	// ErrInvalidConfig: a stage's driver configuration is rejected.
	ErrInvalidConfig = errors.New("invalid driver configuration")
	// ErrInvalidRequest: a call is incomplete or malformed.
	ErrInvalidRequest = errors.New("invalid driver request")
	// ErrNoRoom: the target has no room for another deployment now, e.g. as
	// many previews run as it allows (D126); the call may succeed later.
	ErrNoRoom = errors.New("no room for another deployment")
)

// Capabilities are what a driver can do beyond Publish and Status.
type Capabilities struct {
	// Rollback undoes a deployment.
	Rollback bool
	// Progressive deployments move through rollout steps with Promote.
	Progressive bool
	// Health: Status reflects the running target, not only that the change
	// was made.
	Health bool
	// Preview deploys change requests before they merge (D14) rather than
	// releases.
	Preview bool
	// Versions: the driver publishes the version and notes the release agent
	// prepared for the subject's repository (D185, D196), so the release
	// carries them in Subject.Version and Subject.Notes.
	Versions bool
}

// Missing names the capabilities of need that c lacks, in a fixed order.
func (c Capabilities) Missing(need Capabilities) []string {
	var out []string
	for _, f := range []struct {
		name      string
		have, set bool
	}{
		{"rollback", c.Rollback, need.Rollback},
		{"progressive", c.Progressive, need.Progressive},
		{"health", c.Health, need.Health},
		{"preview", c.Preview, need.Preview},
		{"versions", c.Versions, need.Versions},
	} {
		if f.set && !f.have {
			out = append(out, f.name)
		}
	}
	return out
}

// State is a driver's own record of a deployment: a JSON object, opaque to the
// control plane, stored on the Deployment and handed back on later calls.
type State = json.RawMessage

// EmptyState is a deployment's state before Publish returned.
var EmptyState = State(`{}`)

// Stage is the stage being deployed to.
type Stage struct {
	Name string
	// Config is the stage's driver configuration, a JSON object.
	Config json.RawMessage
}

// Subject is what a deployment deploys: a release, or a change request's head
// for a preview stage.
type Subject struct {
	Repo string // e.g. "owner/name"
	SHA  string // the full commit
	// ReleaseID is the Release's ID; zero for a preview.
	ReleaseID uuid.UUID
	// ChangeRequest is the change request's number for a preview; 0 for a release.
	ChangeRequest int
	// Flags are the feature flags the release introduces, by key (D160); a
	// flag driver publishes them, others ignore them. Never set on a preview.
	Flags []string
	// Commits are the commit of every repository of the project the release
	// records (D180), the subject's own included, in the project's order; empty
	// for a project with one repository. A preview carries one per repository
	// the environment deploys, the anchor's included (M20.1, D261). A driver deploys
	// the commits it knows how to and reports the others in Status.NotDeployed.
	Commits []Commit
	// Version and Notes are the subject repository's version (vX.Y.Z) and its
	// release notes (Markdown) for a driver with Capabilities.Versions
	// (D196). Version is empty when the repository has no new version in the
	// release (nothing changed since its last), and always for a preview.
	Version string
	Notes   string
	// PreviewKey is a preview environment's key, a DNS label, and Hosts the
	// public host of each entry the environment serves, by entry name
	// (M20.1, D261). A ResourceSet may render an Ingress from them. Both are
	// empty for a release and for a preview without a public domain.
	PreviewKey string
	Hosts      map[string]string
}

// Commit is the commit of one repository.
type Commit struct {
	Repo string // e.g. "owner/name"
	SHA  string // the full commit
}

// OtherRepos are the repositories of the subject's commits other than its own:
// the ones a driver of the subject's repository does not deploy (D180).
func (s Subject) OtherRepos() []string {
	var out []string
	for _, c := range s.Commits {
		if c.Repo != s.Repo {
			out = append(out, c.Repo)
		}
	}
	return out
}

// FlagKeyRE is what a feature flag's key looks like (D159, D160).
var FlagKeyRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Preview reports whether the subject is a change request's head.
func (s Subject) Preview() bool { return s.ChangeRequest > 0 }

// Validate checks the subject is a release or a change request, not both.
func (s Subject) Validate() error {
	switch {
	case s.Repo == "" || s.SHA == "":
		return errors.New("subject needs a repo and a commit")
	case s.ChangeRequest < 0:
		return fmt.Errorf("subject: change request %d is not a number", s.ChangeRequest)
	case (s.ReleaseID == uuid.Nil) == (s.ChangeRequest == 0):
		return errors.New("subject is a release or a change request, exactly one")
	case s.Preview() && len(s.Flags) > 0:
		return errors.New("subject: a preview introduces no flags")
	case !s.Preview() && (s.PreviewKey != "" || len(s.Hosts) > 0):
		return errors.New("subject: only a preview has a key and hosts")
	case s.Preview() && s.Version != "":
		return errors.New("subject: a preview has no version")
	case s.Version == "" && s.Notes != "":
		return errors.New("subject: notes without a version")
	}
	if err := s.validateCommits(); err != nil {
		return err
	}
	for i, k := range s.Flags {
		if !FlagKeyRE.MatchString(k) {
			return fmt.Errorf("subject: flag %q is not a flag key", k)
		}
		if slices.Contains(s.Flags[:i], k) {
			return fmt.Errorf("subject: flag %q is listed twice", k)
		}
	}
	return nil
}

// validateCommits checks the commits name each repository once, the subject's
// own at the subject's commit.
func (s Subject) validateCommits() error {
	own := len(s.Commits) == 0
	for i, c := range s.Commits {
		switch {
		case c.Repo == "" || c.SHA == "":
			return errors.New("subject: a commit needs a repo and a commit")
		case slices.ContainsFunc(s.Commits[:i], func(o Commit) bool { return o.Repo == c.Repo }):
			return fmt.Errorf("subject: repo %q has two commits", c.Repo)
		case c.Repo == s.Repo && c.SHA != s.SHA:
			return fmt.Errorf("subject: commits name %s at %s, not the subject's %s", c.Repo, c.SHA, s.SHA)
		}
		own = own || c.Repo == s.Repo
	}
	if !own {
		return fmt.Errorf("subject: commits do not name the subject's repo %s", s.Repo)
	}
	return nil
}

// Deployment is a subject at a stage as the control plane recorded it.
type Deployment struct {
	ID    uuid.UUID
	State State
}

// Request is what every deployment call carries.
type Request struct {
	Stage      Stage
	Subject    Subject
	Deployment Deployment
}

// Validate checks a request before it reaches a driver.
func (r Request) Validate() error {
	if strings.TrimSpace(r.Stage.Name) == "" {
		return errors.New("request needs a stage")
	}
	if err := ValidateObject(r.Stage.Config); err != nil {
		return fmt.Errorf("stage %s config: %w", r.Stage.Name, err)
	}
	if r.Deployment.ID == uuid.Nil {
		return errors.New("request needs a deployment")
	}
	if err := ValidateObject(r.Deployment.State); err != nil {
		return fmt.Errorf("deployment %s state: %w", r.Deployment.ID, err)
	}
	return r.Subject.Validate()
}

// RolloutStep is one step of a progressive rollout.
type RolloutStep struct {
	Name       string
	Percentage int // 0 to 100
	// Flag is the feature flag the step moves, by key, for a flag driver
	// (D160); empty for a driver that rolls out the deployment itself.
	Flag string
}

// Phase is how far a stage is with a deployment.
type Phase string

// Phases.
const (
	// PhaseProgressing: the change is made, the stage does not run it yet.
	PhaseProgressing Phase = "progressing"
	// PhaseReady: the stage runs the subject.
	PhaseReady Phase = "ready"
	// PhaseFailed: the stage will not run it without a new change.
	PhaseFailed Phase = "failed"
)

// Valid reports whether p is a known phase.
func (p Phase) Valid() bool {
	return slices.Contains([]Phase{PhaseProgressing, PhaseReady, PhaseFailed}, p)
}

// Status is what a driver sees of a deployment.
type Status struct {
	Phase Phase
	// Message says what the driver saw, e.g. the version the app reports.
	Message string
	// NotDeployed are the repositories of Subject.Commits the driver does not
	// deploy (D180); not an error.
	NotDeployed []string
}

// Driver deploys a project's commit to one stage. A driver keeps no state
// between calls: what it did is the State it returns, which later calls get
// back. Publish and Rollback may be retried with the same request and must be
// harmless when repeated.
type Driver interface {
	// Name is how stage configuration refers to the driver, e.g. "flux".
	Name() string
	Capabilities() Capabilities
	// ValidateConfig checks a stage's driver configuration (a JSON object)
	// when the project's configuration is saved; a rejection wraps
	// ErrInvalidConfig.
	ValidateConfig(ctx context.Context, config json.RawMessage) error
	// Publish starts deploying the subject: it returns once the change is
	// made, not once it is live.
	Publish(ctx context.Context, r Request) (State, error)
	// Status reports whether the stage runs the subject yet.
	Status(ctx context.Context, r Request) (Status, error)
	// Promote moves the deployment one rollout step on; ErrUnsupported
	// without Capabilities.Progressive.
	Promote(ctx context.Context, r Request, step RolloutStep) (State, error)
	// Rollback puts the stage back to what it ran before the deployment;
	// ErrUnsupported without Capabilities.Rollback.
	Rollback(ctx context.Context, r Request) (State, error)
}

// StepChecker is what a progressive driver implements to check, when the
// project's configuration is saved, that its stage config can do the stage's
// rollout steps (D160), e.g. that a step naming a user group has its rule. A
// driver served out of process is not asked.
type StepChecker interface {
	ValidateSteps(config json.RawMessage, steps []RolloutStep) error
}

// ValidateSteps asks d, if it can say, whether config supports steps; a
// rejection wraps ErrInvalidConfig.
func ValidateSteps(d Driver, config json.RawMessage, steps []RolloutStep) error {
	if c, ok := d.(*checked); ok {
		d = c.d
	}
	if sc, ok := d.(StepChecker); ok {
		return sc.ValidateSteps(config, steps)
	}
	return nil
}

// RepoChecker is what a driver implements when it works with one git provider
// only (D210): it says, before a release is prepared and before each publish,
// whether it can serve a repository. A driver served out of process is not
// asked.
type RepoChecker interface {
	ValidateRepo(ctx context.Context, repo string) error
}

// ValidateRepo asks d, if it can say, whether it serves repo.
func ValidateRepo(ctx context.Context, d Driver, repo string) error {
	if c, ok := d.(*checked); ok {
		d = c.d
	}
	if rc, ok := d.(RepoChecker); ok {
		return rc.ValidateRepo(ctx, repo)
	}
	return nil
}

// ValidateObject checks raw is a JSON object.
func ValidateObject(raw json.RawMessage) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return errors.New("must be a JSON object")
	}
	return nil
}
