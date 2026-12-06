// Package config parses and validates configuration that lives in project
// repos (docs/spec/02: `.factory/config.yaml` is authoritative for a project).
// M2 reads the services section, M3 the workflow, M3.1 the dependencies, M7
// the stages; the rest of the project config arrives with the milestones that
// use it.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/egress"
)

// ProjectConfigPath is where a repo declares its project config.
const ProjectConfigPath = ".factory/config.yaml"

// Project is the parsed `.factory/config.yaml`.
type Project struct {
	// Workflow names the workflow definition the project's issues run: a
	// built-in one (workflows/) or `.factory/workflows/<name>.yaml` (D39).
	Workflow string `json:"workflow,omitempty"`
	// Workflows names a definition per issue type, e.g. {bug: bug-fix}; it
	// takes precedence over Workflow for issues of that type (D94).
	Workflows map[string]string `json:"workflows,omitempty"`
	// Services run next to agent steps and command gates for integration tests
	// (FR-SB-9), reachable on localhost.
	Services []Service `json:"services,omitempty"`
	// Dependencies are baked into a dependency image on top of the toolchain
	// image (M3.1, docs/spec/05), so steps do not download and compile them
	// on every run.
	Dependencies *Dependencies `json:"dependencies,omitempty"`
	// Budgets cap model spend (D53).
	Budgets Budgets `json:"budgets,omitempty"`
	// Egress adds hosts to the platform's egress list for the project's agent,
	// gate and build pods (D80).
	Egress Egress `json:"egress,omitempty"`
	// SpecApproval is "required" when an issue's spec needs a person's approval
	// before it runs, or "off" (the default, also when empty) (D64). Issue labels
	// override it per issue: LabelNeedsSpecApproval and LabelNoSpecApproval.
	SpecApproval string `json:"specApproval,omitempty"`
	// PlanApproval is "required" (the default) when the planner's breakdown of
	// an issue waits for a person's approval in the inbox, or "auto" when it is
	// written to the tracker at once (D273).
	PlanApproval string `json:"planApproval,omitempty"`
	// Triage is "off" (the default, also when empty), "auto" when a read-only
	// triage step picks the workflow each issue runs among the project's
	// selectable ones and the run proceeds with the pick, or "confirm" when a
	// person confirms or overrides the pick first (D220, D270). A
	// `workflow:<name>` label on an issue skips it.
	Triage string `json:"triage,omitempty"`
	// Merge says how the merge queue lands the project's change requests (D88).
	Merge Merge `json:"merge,omitempty"`
	// MergeApproval is "required" when a person approves each change request
	// before the merge queue takes it, or "off" (the default, also when empty)
	// (D92). Issue labels override it: LabelNeedsMergeApproval and
	// LabelNoMergeApproval.
	MergeApproval string `json:"mergeApproval,omitempty"`
	// PreviewChecks says what Frankie does with an open change request no run
	// opened (D151, D158) when the project has a preview stage: "auto" (the
	// default, also when empty) checks its head in a preview and sets the
	// commit status frankie/preview; "human" waits for a person's go-ahead in
	// the approvals inbox before it checks; "off" checks nothing. Since M20.1
	// (D260) it is an alias: "off" turns the project's preview environments off,
	// and any other value leaves them on (EnvironmentsEnabled).
	PreviewChecks string `json:"previewChecks,omitempty"`
	// Stages are where a merged commit is released, in order, and an
	// optional preview stage for change requests before they merge (D113).
	// ParseProject checks them alone; ValidateStages against their drivers.
	Stages []Stage `json:"stages,omitempty"`
	// E2E runs the project's end-to-end suite for stages that verify with
	// e2e-suite (D116).
	E2E *E2E `json:"e2e,omitempty"`
	// Checks are the project's named test suites (M20, D215, D242), by name: a
	// command gate selects them by phase, tag or name, and a stage verifies
	// with one. Suites is the effective list.
	Checks map[string]Suite `json:"checks,omitempty"`
	// Release configures how a release is prepared (D129).
	Release ReleaseSettings `json:"release,omitempty"`
	// Flags opts the project in to feature flags (D159). Enable them when the
	// project starts: issues that start while they are off have none.
	Flags FlagSettings `json:"flags,omitempty"`
	// Tracker configures what Frankie writes to the project's issue tracker
	// (D233).
	Tracker TrackerSettings `json:"tracker,omitempty"`
	// Verify configures Verify runs against deployed stages (M20, D217, D246).
	Verify Verify `json:"verify,omitzero"`
}

// validateStageSuites checks that the suite each stage verifies with exists.
func (p Project) validateStageSuites() []error {
	var errs []error
	suites := p.Suites()
	names := make([]string, len(suites))
	for i, u := range suites {
		names[i] = u.Name
	}
	for _, s := range p.Stages {
		if s.Preview != nil && s.Preview.Seed != "" {
			if _, ok := SuiteByName(suites, s.Preview.Seed); !ok {
				errs = append(errs, fmt.Errorf("stages.%s: preview.seed %q is not a suite of the project (checks: %s)", s.Name, s.Preview.Seed, strings.Join(names, ", ")))
			}
		}
		if !s.Verify.Set() {
			continue
		}
		if _, ok := SuiteByName(suites, s.Verify.Suite); ok {
			continue
		}
		if s.Verify.IsE2ESuite() {
			errs = append(errs, fmt.Errorf("stages.%s: verify %s needs e2e.command", s.Name, VerifyE2ESuite))
			continue
		}
		errs = append(errs, fmt.Errorf("stages.%s: verify suite %q is not a suite of the project (checks: %s)", s.Name, s.Verify.Suite, strings.Join(names, ", ")))
	}
	return errs
}

// MaxTrackerStatusLength bounds a status name in tracker.statuses.
const MaxTrackerStatusLength = 100

// TrackerSettings configures the project's issue tracker (D233 (3)).
type TrackerSettings struct {
	// Statuses name the tracker status each write moves an issue to, instead of
	// the one the tracker's status categories pick (D213 (4)).
	Statuses TrackerStatuses `json:"statuses,omitempty"`
}

// TrackerStatuses are the tracker status names of a project's write-back; an
// empty one leaves the choice to the tracker.
type TrackerStatuses struct {
	// Start is where an issue goes when its run starts.
	Start string `json:"start,omitempty"`
	// Complete is where it goes once its change merged.
	Complete string `json:"complete,omitempty"`
	// Cancel is where it goes when it is canceled.
	Cancel string `json:"cancel,omitempty"`
}

// Names returns the names that are set, keyed start, complete and cancel; nil
// when none is.
func (t TrackerStatuses) Names() map[string]string {
	var out map[string]string
	for k, v := range map[string]string{"start": t.Start, "complete": t.Complete, "cancel": t.Cancel} {
		if v != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

func (t TrackerStatuses) validate() []error {
	var errs []error
	for _, f := range []struct{ key, name string }{{"start", t.Start}, {"complete", t.Complete}, {"cancel", t.Cancel}} {
		switch {
		case f.name == "":
		case strings.TrimSpace(f.name) != f.name:
			errs = append(errs, fmt.Errorf("tracker.statuses.%s: %q has leading or trailing spaces", f.key, f.name))
		case len(f.name) > MaxTrackerStatusLength:
			errs = append(errs, fmt.Errorf("tracker.statuses.%s: the name is longer than %d bytes", f.key, MaxTrackerStatusLength))
		case strings.ContainsFunc(f.name, unicode.IsControl):
			errs = append(errs, fmt.Errorf("tracker.statuses.%s: %q has a control character", f.key, f.name))
		}
	}
	return errs
}

// FlagSettings configures a project's feature flags (D159).
type FlagSettings struct {
	// Enabled makes every story or task name a flag (a `Flag: <key>` line in
	// its text) unless it is labelled no-flag; a bug has none.
	Enabled bool `json:"enabled,omitempty"`
}

// ReleaseSettings configures the project's releases (D129).
type ReleaseSettings struct {
	// Agent runs the release agent: it proposes each release's version bump
	// and writes its notes, and analyses a failed verification. A release
	// that passes every stage is then published as vMAJOR.MINOR.PATCH.
	Agent bool `json:"agent,omitempty"`
}

// Merge approval labels (D92).
const (
	LabelNeedsMergeApproval = "needs-merge-approval"
	LabelNoMergeApproval    = "no-merge-approval"
)

// MergeApprovalRequired reports whether an issue with labels needs a person
// to approve its change request before it merges: a label decides, else the
// project.
func (p Project) MergeApprovalRequired(labels []string) bool {
	return MergeApprovalWithLabels(p.MergeApproval == SpecApprovalRequired, labels)
}

// MergeApprovalWithLabels applies an issue's labels to its project's merge
// approval setting.
func MergeApprovalWithLabels(project bool, labels []string) bool {
	switch {
	case slices.Contains(labels, LabelNoMergeApproval):
		return false
	case slices.Contains(labels, LabelNeedsMergeApproval):
		return true
	}
	return project
}

// Merge is how the merge queue merges a project's change requests.
type Merge struct {
	// Method is squash (the default, also when empty), rebase or merge.
	Method domain.MergeMethod `json:"method,omitempty"`
	// CILogs bounds what the merge queue reads of a failed CI check's log
	// for the coder (D120).
	CILogs domain.CILogLimits `json:"ciLogs,omitzero"`
	// Batch makes the merge queue test several change requests together
	// (M16, D206).
	Batch MergeBatch `json:"batch,omitzero"`
}

// MaxMergeBatchSize is the most change requests a merge queue tests together.
const MaxMergeBatchSize = 10

// MaxMergeBatchWait is the longest the merge queue waits to fill a batch.
const MaxMergeBatchWait = time.Hour

// MergeBatch is how the merge queue batches a project's change requests.
type MergeBatch struct {
	// MaxSize is how many change requests the merge queue tests together (D206);
	// 0 or 1 tests one at a time. 1..10; above 1 requires method squash or merge.
	MaxSize int `json:"maxSize,omitempty"`
	// Wait is how long the queue waits for more change requests when the head
	// entry would start a batch smaller than MaxSize, a Go duration such as
	// "10m" (D206). Empty or "0s": form the batch from what is pending. 0..60m,
	// and only with MaxSize above 1.
	Wait string `json:"wait,omitempty"`
}

// BatchWait is the merge.batch.wait of a validated project; zero when unset.
func (p Project) BatchWait() time.Duration {
	d, _ := time.ParseDuration(p.Merge.Batch.Wait)
	return d
}

// MergeMethod is the project's merge method, squash unless it chose another.
func (p Project) MergeMethod() domain.MergeMethod {
	if p.Merge.Method == "" {
		return domain.MergeSquash
	}
	return p.Merge.Method
}

// Preview check settings (D151, D158).
const (
	PreviewChecksAuto  = "auto"
	PreviewChecksHuman = "human"
	PreviewChecksOff   = "off"
)

// PreviewChecksMode is how the project checks change requests no run opened:
// auto unless it chose another.
func (p Project) PreviewChecksMode() string {
	if p.PreviewChecks == "" {
		return PreviewChecksAuto
	}
	return p.PreviewChecks
}

// Spec approval settings and the issue labels that override them (D64).
const (
	SpecApprovalRequired   = "required"
	SpecApprovalOff        = "off"
	LabelNeedsSpecApproval = "needs-spec-approval"
	LabelNoSpecApproval    = "no-spec-approval"
)

// Plan approval settings (D273).
const (
	PlanApprovalRequired = "required"
	PlanApprovalAuto     = "auto"
)

// PlanApprovalMode is the setting with its default: PlanApprovalRequired
// unless the config says auto.
func (p Project) PlanApprovalMode() string {
	if p.PlanApproval == PlanApprovalAuto {
		return PlanApprovalAuto
	}
	return PlanApprovalRequired
}

// TriageMode is the triage setting with its default: domain.TriageOff unless
// the config says auto or confirm (D270).
func (p Project) TriageMode() string {
	switch p.Triage {
	case domain.TriageAuto, domain.TriageConfirm:
		return p.Triage
	}
	return domain.TriageOff
}

// WorkflowFor names the definition issues of issueType run: the project's
// for that type, else the project's, else "" (the platform's default).
func (p Project) WorkflowFor(issueType string) string {
	if name := p.Workflows[issueType]; name != "" {
		return name
	}
	return p.Workflow
}

// RequiresSpecApproval reports whether the project's issues need an approved spec
// unless a label says otherwise.
func (p Project) RequiresSpecApproval() bool { return p.SpecApproval == SpecApprovalRequired }

// Egress is what a project adds to the platform's egress list (D80). It is
// read from the base branch when a run starts, so a change to it takes effect
// for runs started after it merges; `.factory/**` is a protected path.
type Egress struct {
	// Allow lists plain hostnames the project's pods may reach on port 443.
	Allow []string `json:"allow,omitempty"`
}

// Budgets cap what a project's work may spend on models, in USD, enforced
// by the LLM gateway through each session's virtual key (D53). Zero means
// the platform's default.
type Budgets struct {
	// IssueUSD caps all runs of one issue together.
	IssueUSD float64 `json:"issueUSD,omitempty"`
}

// MaxIssueBudgetUSD bounds a project's issue budget.
const MaxIssueBudgetUSD = 1000

// Dependencies declares how to warm a repo's dependencies, for any ecosystem:
// which files the warm-up reads, and the command that downloads, and where it
// can, pre-compiles them. The platform knows nothing per language.
type Dependencies struct {
	// Files are globs from the repo root (as in protected paths: `**` spans
	// directories). mise.toml and mise.lock are always added, so the
	// toolchain's tools and tasks resolve in the warm-up.
	Files []string `json:"files"`
	// Run is a shell command run from the directory holding the files, as the
	// agent user with the sandbox environment.
	Run string `json:"run"`
}

// Matches reports whether the repo path p is one of the declared files.
func (d Dependencies) Matches(p string) bool {
	_, ok := MatchProtected(d.Files, p)
	return ok
}

const (
	maxDependencyPatterns = 50
	maxDependencyRun      = 2000
)

func (d Dependencies) validate() []error {
	var errs []error
	switch {
	case len(d.Files) == 0:
		errs = append(errs, errors.New("dependencies.files: at least one file is required"))
	case len(d.Files) > maxDependencyPatterns:
		errs = append(errs, fmt.Errorf("dependencies.files: %d patterns, at most %d", len(d.Files), maxDependencyPatterns))
	}
	for i, f := range d.Files {
		if err := validGlob(f); err != nil {
			errs = append(errs, fmt.Errorf("dependencies.files[%d]: %w", i, err))
		}
	}
	switch {
	case strings.TrimSpace(d.Run) == "":
		errs = append(errs, errors.New("dependencies.run: is required"))
	case len(d.Run) > maxDependencyRun || strings.ContainsRune(d.Run, 0):
		errs = append(errs, fmt.Errorf("dependencies.run: must be at most %d bytes of text", maxDependencyRun))
	}
	return errs
}

// Service is one sidecar service. In the file it is either an image reference
// ("postgres:17") or an object; well-known images get defaults from the catalog.
type Service struct {
	Name  string            `json:"name"`
	Image string            `json:"image"`
	Port  int               `json:"port,omitempty"` // checked before the step's commands start
	Env   map[string]string `json:"env,omitempty"`

	// From the catalog only, never from the repo.
	RunAsUser *int64 `json:"-"` // the image's own non-root user
	DataDir   string `json:"-"` // writable directory the image needs (an emptyDir)
}

// UnmarshalJSON accepts the "image:tag" shorthand or a strict object.
func (s *Service) UnmarshalJSON(b []byte) error {
	var short string
	if err := json.Unmarshal(b, &short); err == nil {
		*s = Service{Image: short}
		return nil
	}
	type plain Service
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p plain
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("service: %w", err)
	}
	*s = Service(p)
	return nil
}

// catalogEntry fills in what a well-known image needs to run in a sandbox:
// restricted Pod Security (non-root), no setup by hand, a port to wait for.
type catalogEntry struct {
	port      int
	env       map[string]string
	runAsUser int64
	dataDir   string
}

// catalog is keyed by the image's repository name without registry or tag.
var catalog = map[string]catalogEntry{
	// Trust auth on localhost only: the sidecar is reachable only inside the pod.
	"postgres": {port: 5432, runAsUser: 999, dataDir: "/var/lib/postgresql/data",
		env: map[string]string{"POSTGRES_HOST_AUTH_METHOD": "trust", "PGDATA": "/var/lib/postgresql/data/pgdata"}},
	"redis": {port: 6379, runAsUser: 999, dataDir: "/data"},
}

var (
	imageRE  = regexp.MustCompile(`^[a-z0-9]+([._/:@-][a-zA-Z0-9_.-]+)*$`)
	envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// repositoryName is "postgres" for "docker.io/library/postgres:17".
func repositoryName(image string) string {
	ref := image
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref[strings.LastIndex(ref, "/")+1:]
}

// ParseProject parses and validates `.factory/config.yaml`. maxServices is the
// platform's limit per pod (profile configuration, docs/spec/09).
func ParseProject(raw []byte, maxServices int) (Project, error) {
	var p Project
	if err := yaml.UnmarshalStrict(raw, &p); err != nil {
		return Project{}, fmt.Errorf("%s: %w", ProjectConfigPath, err)
	}
	if len(p.Services) > maxServices {
		return Project{}, fmt.Errorf("%s: %d services declared, the platform allows %d per pod", ProjectConfigPath, len(p.Services), maxServices)
	}
	var errs []error
	if p.Workflow != "" && (!identifierRE.MatchString(p.Workflow) || len(p.Workflow) > maxIdentifierLength) {
		errs = append(errs, fmt.Errorf("workflow: %q must be lowercase letters, digits and dashes, at most %d characters", p.Workflow, maxIdentifierLength))
	}
	if p.Dependencies != nil {
		errs = append(errs, p.Dependencies.validate()...)
	}
	// YAML reads an unquoted off as false, so the boolean forms are accepted too.
	switch p.SpecApproval {
	case "true":
		p.SpecApproval = SpecApprovalRequired
	case "false":
		p.SpecApproval = SpecApprovalOff
	}
	if p.SpecApproval != "" && p.SpecApproval != SpecApprovalRequired && p.SpecApproval != SpecApprovalOff {
		errs = append(errs, fmt.Errorf("specApproval: %q must be %q or %q", p.SpecApproval, SpecApprovalRequired, SpecApprovalOff))
	}
	// YAML reads an unquoted off as false; a plan that needs no approval is auto.
	switch p.PlanApproval {
	case "true":
		p.PlanApproval = PlanApprovalRequired
	case "false":
		p.PlanApproval = PlanApprovalAuto
	}
	if p.PlanApproval != "" && p.PlanApproval != PlanApprovalRequired && p.PlanApproval != PlanApprovalAuto {
		errs = append(errs, fmt.Errorf("planApproval: %q must be %q or %q", p.PlanApproval, PlanApprovalRequired, PlanApprovalAuto))
	}
	// YAML reads an unquoted off as false.
	if p.Triage == "false" {
		p.Triage = domain.TriageOff
	}
	if p.Triage != "" && p.Triage != domain.TriageOff && p.Triage != domain.TriageAuto && p.Triage != domain.TriageConfirm {
		errs = append(errs, fmt.Errorf("triage: %q must be %q, %q or %q", p.Triage, domain.TriageOff, domain.TriageAuto, domain.TriageConfirm))
	}
	switch p.MergeApproval {
	case "true":
		p.MergeApproval = SpecApprovalRequired
	case "false":
		p.MergeApproval = SpecApprovalOff
	}
	if p.MergeApproval != "" && p.MergeApproval != SpecApprovalRequired && p.MergeApproval != SpecApprovalOff {
		errs = append(errs, fmt.Errorf("mergeApproval: %q must be %q or %q", p.MergeApproval, SpecApprovalRequired, SpecApprovalOff))
	}
	// YAML reads an unquoted off as false.
	switch p.PreviewChecks {
	case "true":
		p.PreviewChecks = PreviewChecksAuto
	case "false":
		p.PreviewChecks = PreviewChecksOff
	}
	if m := p.PreviewChecks; m != "" && m != PreviewChecksAuto && m != PreviewChecksHuman && m != PreviewChecksOff {
		errs = append(errs, fmt.Errorf("previewChecks: %q must be %q, %q or %q", m, PreviewChecksAuto, PreviewChecksHuman, PreviewChecksOff))
	}
	for t, name := range p.Workflows {
		if !domain.IssueType(t).Valid() {
			errs = append(errs, fmt.Errorf("workflows: %q is not an issue type (issue, epic, story, task or bug)", t))
		}
		if !identifierRE.MatchString(name) {
			errs = append(errs, fmt.Errorf("workflows.%s: %q is not a workflow name", t, name))
		}
	}
	if m := p.Merge.Method; m != "" {
		if err := m.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("merge.method: %w", err))
		}
	}
	if err := p.Merge.CILogs.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("merge.ciLogs: %w", err))
	}
	if n := p.Merge.Batch.MaxSize; n < 0 || n > MaxMergeBatchSize {
		errs = append(errs, fmt.Errorf("merge.batch.maxSize: %d must be between 0 and %d (0 and 1 merge one change request at a time)", n, MaxMergeBatchSize))
	} else if n > 1 && p.MergeMethod() == domain.MergeRebase {
		errs = append(errs, fmt.Errorf("merge.batch.maxSize: %d needs merge.method squash or merge, not rebase (rebased commits do not keep the tested ancestry)", n))
	}
	if w := p.Merge.Batch.Wait; w != "" {
		d, err := time.ParseDuration(w)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("merge.batch.wait: %q is not a duration such as 10m", w))
		case d < 0 || d > MaxMergeBatchWait:
			errs = append(errs, fmt.Errorf("merge.batch.wait: %s must be between 0 and %s", w, MaxMergeBatchWait))
		case d > 0 && p.Merge.Batch.MaxSize <= 1:
			errs = append(errs, fmt.Errorf("merge.batch.wait: %s needs merge.batch.maxSize above 1", w))
		}
	}
	errs = append(errs, p.Tracker.Statuses.validate()...)
	if b := p.Budgets.IssueUSD; b < 0 || b > MaxIssueBudgetUSD {
		errs = append(errs, fmt.Errorf("budgets.issueUSD: %v must be between 0 (the platform's default) and %d", b, MaxIssueBudgetUSD))
	}
	if err := egress.ValidateProjectHosts(p.Egress.Allow); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, validateStages(p.Stages)...)
	errs = append(errs, p.Verify.validate(p.Stages)...)
	if p.E2E != nil {
		errs = append(errs, p.E2E.validate()...)
	}
	if p.Release.Agent && len(p.Stages) == 0 {
		errs = append(errs, errors.New("release.agent: the release agent needs stages to release to"))
	}
	seen := map[string]bool{}
	for i := range p.Services {
		s := &p.Services[i]
		if !imageRE.MatchString(s.Image) {
			errs = append(errs, fmt.Errorf("services[%d]: image %q is not an image reference", i, s.Image))
			continue
		}
		repo := repositoryName(s.Image)
		if s.Name == "" {
			s.Name = repo
		}
		if c, ok := catalog[repo]; ok {
			if s.Port == 0 {
				s.Port = c.port
			}
			env := maps.Clone(c.env)
			if env == nil {
				env = map[string]string{}
			}
			maps.Copy(env, s.Env) // the repo's values win
			s.Env, s.RunAsUser, s.DataDir = env, &c.runAsUser, c.dataDir
		}
		if msgs := validation.IsDNS1123Label(s.Name); len(msgs) > 0 || len(s.Name) > 40 {
			errs = append(errs, fmt.Errorf("services[%d]: name %q must be a DNS label of at most 40 characters", i, s.Name))
		}
		if seen[s.Name] {
			errs = append(errs, fmt.Errorf("services[%d]: duplicate name %q", i, s.Name))
		}
		seen[s.Name] = true
		if s.Port < 0 || s.Port > 65535 {
			errs = append(errs, fmt.Errorf("services[%d]: port %d out of range", i, s.Port))
		}
		for _, k := range slices.Sorted(maps.Keys(s.Env)) {
			if !envKeyRE.MatchString(k) {
				errs = append(errs, fmt.Errorf("services[%d]: env name %q is invalid", i, k))
			}
		}
	}
	errs = append(errs, p.validateChecks()...)
	errs = append(errs, p.validateStageSuites()...)
	if err := errors.Join(errs...); err != nil {
		return Project{}, fmt.Errorf("%s: %w", ProjectConfigPath, err)
	}
	return p, nil
}
