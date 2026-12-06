package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// Named test suites (M20, D215, D242). A project declares them under `checks`
// in `.factory/config.yaml`; a command gate selects them by phase, tag or name
// instead of listing raw commands, and a stage verifies a release with one.

// Phases a suite runs in. run is a run's command gates (before the change
// request opens and after a change sends the run back); queue is the merge
// queue's re-check of a change request on its updated branch.
const (
	PhaseRun   = "run"
	PhaseQueue = "queue"
)

// Names of the suites a project has without declaring them.
const (
	SuiteLint = "lint"
	SuiteTest = "test"
	// SuiteE2E is the suite the project's `e2e` section stands for, and the one
	// the legacy `verify: e2e-suite` names (D116).
	SuiteE2E = "e2e"
)

// Limits of `checks`.
const (
	MaxSuites          = 50
	MaxSuiteCommands   = 10
	MaxSuitePaths      = 50
	MaxSuiteTags       = 10
	MinSuiteTimeout    = 10 * time.Second
	MaxSuiteTimeout    = 2 * time.Hour
	maxSuiteCommandLen = 4000
)

var (
	// suiteNameRE is what a suite is called: a name stays readable in a commit
	// status context (`frankie/<suite>`) and a log line.
	suiteNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9:._-]{0,62}$`)
	suiteTagRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9:._-]{0,31}$`)
)

// ValidSuiteName reports whether s is a valid suite name.
func ValidSuiteName(s string) bool { return suiteNameRE.MatchString(s) }

// Suite is one named group of commands (D215). Its JSON form is part of
// recorded workflow histories (Snapshot.Suites): renaming or retyping a field
// breaks replay of runs that snapshotted the old form.
type Suite struct {
	// Name is the key under `checks`; ParseProject sets it.
	Name string `json:"name"`
	// Run is the suite's commands, run in order from the repository's root. In
	// the file it is one command or a list.
	Run []string `json:"run"`
	// Paths are doublestar-style globs, relative to the repository root as in
	// protected paths (`**` spans directories): the suite runs when a change
	// touches one. Empty: always.
	Paths []string `json:"paths,omitempty"`
	// Repos are the repositories the suite runs in, for a project that spans
	// several. Empty: the primary.
	Repos []string `json:"repos,omitempty"`
	// Services are the names, from the project's `services`, the suite's pod
	// runs. nil (omitted): all of them, as a gate does today; empty: none.
	Services []string `json:"services"`
	// Phases are where a gate selecting by phase runs the suite: PhaseRun and
	// PhaseQueue. nil (omitted): both; empty: only when a gate or a stage names
	// it or one of its tags.
	Phases []string `json:"phases"`
	// Tags are free labels a gate selects by.
	Tags []string `json:"tags,omitempty"`
	// Timeout bounds the suite's commands together; zero: the gate's.
	Timeout Duration `json:"timeout,omitempty"`
	// Results is the JUnit XML file the suite writes, relative to the
	// repository, read when a stage verifies with the suite;
	// DefaultE2EResults when empty.
	Results string `json:"results,omitempty"`
}

// suiteFile is the file's form of a suite: the same fields, and a command that
// may be a string.
type suiteFile struct {
	Name     string    `json:"name,omitempty"`
	Run      stringsOr `json:"run"`
	Paths    []string  `json:"paths,omitempty"`
	Repos    []string  `json:"repos,omitempty"`
	Services []string  `json:"services"`
	Phases   []string  `json:"phases"`
	Tags     []string  `json:"tags,omitempty"`
	Timeout  Duration  `json:"timeout,omitempty"`
	Results  string    `json:"results,omitempty"`
}

// stringsOr is a string or a list of strings.
type stringsOr []string

func (s *stringsOr) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*s = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("must be a command or a list of commands")
	}
	*s = many
	return nil
}

// UnmarshalJSON accepts the strict object of a `checks` entry, with run a
// command or a list of them.
func (s *Suite) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f suiteFile
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("check: %w", err)
	}
	*s = Suite{Name: f.Name, Run: f.Run, Paths: f.Paths, Repos: f.Repos, Services: f.Services,
		Phases: f.Phases, Tags: f.Tags, Timeout: f.Timeout, Results: f.Results}
	return nil
}

// InPhase reports whether a gate selecting by phase runs the suite.
func (s Suite) InPhase(phase string) bool {
	if s.Phases == nil {
		return phase == PhaseRun || phase == PhaseQueue
	}
	return slices.Contains(s.Phases, phase)
}

// HasTag reports whether the suite carries tag.
func (s Suite) HasTag(tag string) bool { return slices.Contains(s.Tags, tag) }

// ResultsPath is the JUnit XML file the suite writes, relative to the
// repository.
func (s Suite) ResultsPath() string {
	if s.Results == "" {
		return DefaultE2EResults
	}
	return s.Results
}

// MatchPaths reports whether a change that touched changed (repository-relative
// paths) calls for the suite: it declares no paths, or one of its globs matches
// one of them. A caller that could not list the change completely runs the
// suite without asking (fail open).
func MatchPaths(s Suite, changed []string) bool {
	if len(s.Paths) == 0 {
		return true
	}
	for _, p := range changed {
		if _, ok := MatchProtected(s.Paths, p); ok {
			return true
		}
	}
	return false
}

// Suites is the project's effective suites, sorted by name: its `checks`, or
// when it declares none the implicit lint (`mise run lint`) and test (`mise run
// test`) every gate runs by default; and, unless `checks` names one, the suite
// `e2e` that stands for the `e2e` section (command and results), which no gate
// runs by phase. Each call returns fresh values.
func (p Project) Suites() []Suite {
	out := make([]Suite, 0, len(p.Checks)+3)
	for name, s := range p.Checks {
		s.Name = name
		out = append(out, cloneSuite(s))
	}
	if len(p.Checks) == 0 {
		out = append(out,
			Suite{Name: SuiteLint, Run: []string{defaultCommandLint}, Phases: []string{PhaseRun, PhaseQueue}, Tags: []string{SuiteLint}},
			Suite{Name: SuiteTest, Run: []string{defaultCommandTest}, Phases: []string{PhaseRun, PhaseQueue}, Tags: []string{SuiteTest}},
		)
	}
	if _, explicit := p.Checks[SuiteE2E]; !explicit && p.E2E != nil {
		out = append(out, Suite{Name: SuiteE2E, Run: []string{p.E2E.Command}, Phases: []string{}, Tags: []string{SuiteE2E}, Results: p.E2E.ResultsPath()})
	}
	slices.SortFunc(out, func(a, b Suite) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func cloneSuite(s Suite) Suite {
	s.Run = slices.Clone(s.Run)
	s.Paths = slices.Clone(s.Paths)
	s.Repos = slices.Clone(s.Repos)
	s.Services = slices.Clone(s.Services)
	s.Phases = slices.Clone(s.Phases)
	s.Tags = slices.Clone(s.Tags)
	return s
}

// SuiteByName finds a suite of the effective list.
func SuiteByName(suites []Suite, name string) (Suite, bool) {
	for _, s := range suites {
		if s.Name == name {
			return s, true
		}
	}
	return Suite{}, false
}

// SuiteSelector is how a command gate picks suites: by phase, by tag or by name
// (`gate: {type: command, suites: {phase: run}}`). Exactly one is set.
type SuiteSelector struct {
	// Phase picks every suite that runs in PhaseRun or PhaseQueue.
	Phase string `json:"phase,omitempty"`
	// Tags pick every suite carrying at least one of the tags, whatever its
	// phases.
	Tags []string `json:"tags,omitempty"`
	// Names pick the named suites, in this order.
	Names []string `json:"names,omitempty"`
}

func (s SuiteSelector) validate() []error {
	var errs []error
	set := 0
	if s.Phase != "" {
		set++
		if s.Phase != PhaseRun && s.Phase != PhaseQueue {
			errs = append(errs, fmt.Errorf("phase %q must be %s or %s", s.Phase, PhaseRun, PhaseQueue))
		}
	}
	if len(s.Tags) > 0 {
		set++
		errs = append(errs, validateTags("tags", s.Tags)...)
	}
	if len(s.Names) > 0 {
		set++
		seen := map[string]bool{}
		for _, n := range s.Names {
			switch {
			case !suiteNameRE.MatchString(n):
				errs = append(errs, fmt.Errorf("names: %q is not a suite name", n))
			case seen[n]:
				errs = append(errs, fmt.Errorf("names: %q is listed twice", n))
			}
			seen[n] = true
		}
		if len(s.Names) > MaxSuites {
			errs = append(errs, fmt.Errorf("names: %d names, at most %d", len(s.Names), MaxSuites))
		}
	}
	if set != 1 {
		errs = append(errs, errors.New("needs exactly one of phase, tags or names"))
	}
	return errs
}

// SelectSuites picks the suites a gate runs from the effective list. A phase or
// a tag selector returns them in the list's order; a name selector in the
// order named, with the names the list lacks in missing.
func SelectSuites(suites []Suite, sel SuiteSelector) (selected []Suite, missing []string) {
	switch {
	case sel.Phase != "":
		for _, s := range suites {
			if s.InPhase(sel.Phase) {
				selected = append(selected, s)
			}
		}
	case len(sel.Tags) > 0:
		for _, s := range suites {
			if slices.ContainsFunc(sel.Tags, s.HasTag) {
				selected = append(selected, s)
			}
		}
	default:
		for _, n := range sel.Names {
			if s, ok := SuiteByName(suites, n); ok {
				selected = append(selected, s)
			} else {
				missing = append(missing, n)
			}
		}
	}
	return selected, missing
}

// CheckSuites reports the command gates of the workflow whose suite selector
// names a suite the project lacks or picks none, which a run would otherwise
// find only when the gate runs.
func (w Workflow) CheckSuites(suites []Suite) error {
	var errs []error
	check := func(id string, g *Gate) {
		if g != nil && g.Type == domain.GateBenchmark {
			if _, ok := SuiteByName(suites, g.Suite); !ok {
				errs = append(errs, fmt.Errorf("workflow %s: gate %s names the suite %q, which the project does not declare", w.Name, id, g.Suite))
			}
			return
		}
		if g == nil || g.Type != domain.GateCommand || g.Suites == nil {
			return
		}
		sel, missing := SelectSuites(suites, *g.Suites)
		switch {
		case len(missing) > 0:
			errs = append(errs, fmt.Errorf("workflow %s: gate %s names suites the project does not declare: %s", w.Name, id, strings.Join(missing, ", ")))
		case len(sel) == 0:
			errs = append(errs, fmt.Errorf("workflow %s: gate %s selects no suite of the project", w.Name, id))
		}
	}
	for i, s := range w.Steps {
		id := s.ID
		if id == "" {
			id = fmt.Sprintf("steps[%d]", i)
		}
		check(id, s.Gate)
		for j, b := range s.Parallel {
			check(fmt.Sprintf("%s.parallel[%d]", id, j), b.Gate)
		}
	}
	return errors.Join(errs...)
}

// CheckSuiteRepos reports a suite that names a repository outside repos, the
// project's own (case-insensitive).
func CheckSuiteRepos(suites []Suite, repos []string) error {
	var errs []error
	for _, s := range suites {
		for _, r := range s.Repos {
			if !slices.ContainsFunc(repos, func(m string) bool { return strings.EqualFold(m, r) }) {
				errs = append(errs, fmt.Errorf("checks.%s: repos: %q is not a repository of the project", s.Name, r))
			}
		}
	}
	return errors.Join(errs...)
}

func validateTags(at string, tags []string) []error {
	var errs []error
	if len(tags) > MaxSuiteTags {
		errs = append(errs, fmt.Errorf("%s: %d tags, at most %d", at, len(tags), MaxSuiteTags))
	}
	seen := map[string]bool{}
	for _, t := range tags {
		switch {
		case !suiteTagRE.MatchString(t):
			errs = append(errs, fmt.Errorf("%s: %q must be lowercase letters, digits and : . _ -, at most 32 characters", at, t))
		case seen[t]:
			errs = append(errs, fmt.Errorf("%s: %q is listed twice", at, t))
		}
		seen[t] = true
	}
	return errs
}

// validateChecks checks `checks` against the project's services (named by now)
// and sets each suite's name and default phases. Its repos can be checked only
// with the project's repositories (CheckSuiteRepos).
func (p *Project) validateChecks() []error {
	var errs []error
	if len(p.Checks) > MaxSuites {
		errs = append(errs, fmt.Errorf("checks: %d suites, at most %d", len(p.Checks), MaxSuites))
	}
	services := map[string]bool{}
	for _, s := range p.Services {
		services[s.Name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(p.Checks)) {
		s := p.Checks[name]
		at := "checks." + name
		if !suiteNameRE.MatchString(name) {
			errs = append(errs, fmt.Errorf("checks: %q is not a suite name (lowercase letters, digits and : . _ -, at most 63 characters, starting with a letter or digit)", name))
			continue
		}
		if s.Name != "" && s.Name != name {
			errs = append(errs, fmt.Errorf("%s: name %q is not the key (the key names the suite)", at, s.Name))
		}
		s.Name = name
		errs = append(errs, s.validate(at, services)...)
		if s.Phases == nil {
			s.Phases = []string{PhaseRun, PhaseQueue}
		}
		p.Checks[name] = s
	}
	return errs
}

func (s Suite) validate(at string, services map[string]bool) []error {
	var errs []error
	switch {
	case len(s.Run) == 0:
		errs = append(errs, fmt.Errorf("%s.run: at least one command is required", at))
	case len(s.Run) > MaxSuiteCommands:
		errs = append(errs, fmt.Errorf("%s.run: %d commands, at most %d", at, len(s.Run), MaxSuiteCommands))
	}
	for i, c := range s.Run {
		switch {
		case strings.TrimSpace(c) == "":
			errs = append(errs, fmt.Errorf("%s.run[%d]: is empty", at, i))
		case len(c) > maxSuiteCommandLen || strings.ContainsRune(c, 0):
			errs = append(errs, fmt.Errorf("%s.run[%d]: must be at most %d bytes of text", at, i, maxSuiteCommandLen))
		}
	}
	if len(s.Paths) > MaxSuitePaths {
		errs = append(errs, fmt.Errorf("%s.paths: %d patterns, at most %d", at, len(s.Paths), MaxSuitePaths))
	}
	for i, g := range s.Paths {
		if err := validGlob(g); err != nil {
			errs = append(errs, fmt.Errorf("%s.paths[%d]: %w", at, i, err))
		}
	}
	seen := map[string]bool{}
	for _, r := range s.Repos {
		switch {
		case !strings.Contains(r, "/") || strings.ContainsAny(r, " \t\n") || strings.HasPrefix(r, "/") || strings.HasSuffix(r, "/"):
			errs = append(errs, fmt.Errorf("%s.repos: %q must be a repository such as owner/name", at, r))
		case seen[strings.ToLower(r)]:
			errs = append(errs, fmt.Errorf("%s.repos: %q is listed twice", at, r))
		}
		seen[strings.ToLower(r)] = true
	}
	seen = map[string]bool{}
	for _, svc := range s.Services {
		switch {
		case !services[svc]:
			errs = append(errs, fmt.Errorf("%s.services: %q is not one of the project's services", at, svc))
		case seen[svc]:
			errs = append(errs, fmt.Errorf("%s.services: %q is listed twice", at, svc))
		}
		seen[svc] = true
	}
	seen = map[string]bool{}
	for _, ph := range s.Phases {
		switch {
		case ph != PhaseRun && ph != PhaseQueue:
			errs = append(errs, fmt.Errorf("%s.phases: %q must be %s or %s", at, ph, PhaseRun, PhaseQueue))
		case seen[ph]:
			errs = append(errs, fmt.Errorf("%s.phases: %q is listed twice", at, ph))
		}
		seen[ph] = true
	}
	errs = append(errs, validateTags(at+".tags", s.Tags)...)
	if t := time.Duration(s.Timeout); t != 0 && (t < MinSuiteTimeout || t > MaxSuiteTimeout) {
		errs = append(errs, fmt.Errorf("%s.timeout: %s must be between %s and %s", at, t, MinSuiteTimeout, MaxSuiteTimeout))
	}
	if r := s.Results; r != "" {
		if path.IsAbs(r) || path.Clean(r) != r || r == "." || strings.HasPrefix(r, "../") || r == ".." {
			errs = append(errs, fmt.Errorf("%s.results: %q must be a clean path inside the repository", at, r))
		}
	}
	return errs
}
