package activities

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

// statusCall is one SetCommitStatus a spyProvider saw.
type statusCall struct {
	Repo, SHA, Context string
	State              domain.CheckState
	Description, URL   string
}

// spyProvider answers Compare with the files it is given and records the
// commit statuses it is asked to set; the rest is the embedded provider's.
type spyProvider struct {
	connectors.Provider
	mu         sync.Mutex
	files      []string
	incomplete bool
	compareErr error
	compares   []string // repo base...head
	statuses   []statusCall
	statusErr  error
}

func (p *spyProvider) Compare(_ context.Context, repo, base, head string) ([]domain.ChangedFile, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.compares = append(p.compares, repo+" "+base+"..."+head)
	if p.compareErr != nil {
		return nil, false, p.compareErr
	}
	var out []domain.ChangedFile
	for _, f := range p.files {
		out = append(out, domain.ChangedFile{Filename: f, Status: "modified"})
	}
	return out, !p.incomplete, nil
}

func (p *spyProvider) SetCommitStatus(_ context.Context, repo, sha, statusContext string, state domain.CheckState, description, targetURL string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statuses = append(p.statuses, statusCall{repo, sha, statusContext, state, description, targetURL})
	return p.statusErr
}

func (p *spyProvider) contexts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, s := range p.statuses {
		out = append(out, s.Context+"="+string(s.State))
	}
	return out
}

// M20 (D243): the suites a change calls for run, the others are skipped and
// recorded; a diff the provider cannot list in full runs everything.
func TestFilterSuitesSkipsSuitesWhosePathsAreNotTouched(t *testing.T) {
	suites := []config.Suite{
		{Name: "backend", Run: []string{"go test ./..."}, Paths: []string{"**/*.go", "go.mod"}, Timeout: config.Duration(10 * time.Minute)},
		{Name: "web", Run: []string{"bun test"}, Paths: []string{"web/**"}, Services: []string{}},
		{Name: "lint", Run: []string{"mise run lint"}},
	}
	for _, tt := range []struct {
		name       string
		files      []string
		incomplete bool
		err        error
		want       map[string]string // suite -> skip reason
	}{
		{"go change", []string{"internal/x/x.go"}, false, nil, map[string]string{"web": SkipNoMatchingPaths}},
		{"web change", []string{"web/src/a.ts"}, false, nil, map[string]string{"backend": SkipNoMatchingPaths}},
		{"docs change", []string{"README.md"}, false, nil, map[string]string{"backend": SkipNoMatchingPaths, "web": SkipNoMatchingPaths}},
		{"a diff too large to list runs everything", []string{"README.md"}, true, nil, map[string]string{}},
		{"a diff that cannot be read runs everything", nil, false, errors.New("rate limited"), map[string]string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spy := &spyProvider{files: tt.files, incomplete: tt.incomplete, compareErr: tt.err}
			a := &Activities{GitHub: spy, Log: quietLog()}
			got, err := a.FilterSuites(t.Context(), SuiteFilterRequest{Repos: []SuiteFilterRepo{{Repo: "o/r", BaseSHA: "base", HeadSHA: "head", Suites: suites}}})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 || got[0].Name != "backend" || got[0].Timeout != 10*time.Minute || got[1].Services == nil || got[2].Services != nil {
				t.Fatalf("runs = %+v, want the three suites in order with their commands, timeouts and services", got)
			}
			skipped := map[string]string{}
			for _, r := range got {
				if r.Skip != "" {
					skipped[r.Name] = r.Skip
				}
			}
			if len(skipped) != len(tt.want) {
				t.Fatalf("skipped = %v, want %v", skipped, tt.want)
			}
			for n, why := range tt.want {
				if skipped[n] != why {
					t.Errorf("skipped = %v, want %v", skipped, tt.want)
				}
			}
		})
	}
}

// Nothing to compare when no suite has paths: the provider is never asked.
func TestFilterSuitesDoesNotListAChangeNoSuiteFiltersOn(t *testing.T) {
	spy := &spyProvider{}
	a := &Activities{GitHub: spy, Log: quietLog()}
	got, err := a.FilterSuites(t.Context(), SuiteFilterRequest{Repos: []SuiteFilterRepo{{Repo: "o/r", BaseSHA: "b", HeadSHA: "h",
		Suites: []config.Suite{{Name: "lint", Run: []string{"mise run lint"}}}}}})
	if err != nil || len(got) != 1 || got[0].Skip != "" || len(spy.compares) != 0 {
		t.Errorf("runs %+v, err %v, compares %v", got, err, spy.compares)
	}
}

// Each repository is compared from its own base to its own head.
func TestFilterSuitesComparesEachRepositoryFromItsOwnBase(t *testing.T) {
	spy := &spyProvider{files: []string{"a.go"}}
	a := &Activities{GitHub: spy, Log: quietLog()}
	s := config.Suite{Name: "unit", Run: []string{"t"}, Paths: []string{"**/*.go"}}
	got, err := a.FilterSuites(t.Context(), SuiteFilterRequest{Repos: []SuiteFilterRepo{
		{Repo: "o/web", BaseSHA: "b1", HeadSHA: "h1", Suites: []config.Suite{s}},
		{Repo: "o/mobile", BaseSHA: "b2", HeadSHA: "h2", Suites: []config.Suite{s}},
	}})
	if err != nil || len(got) != 2 || got[0].Repo != "o/web" || got[1].Repo != "o/mobile" {
		t.Fatalf("runs %+v, err %v", got, err)
	}
	if !slices.Equal(spy.compares, []string{"o/web b1...h1", "o/mobile b2...h2"}) {
		t.Errorf("compares = %v", spy.compares)
	}
}

func TestSuiteResults(t *testing.T) {
	exit := func(c int) *int { return &c }
	cmd := func(suite, repo, command string, code *int) domain.CommandResult {
		return domain.CommandResult{Suite: suite, Repo: repo, Command: command, ExitCode: code}
	}
	run := func(name, repo string) SuiteRun { return SuiteRun{Name: name, Repo: repo} }
	skipped := SuiteRun{Name: "web", Repo: "o/r", Skip: SkipNoMatchingPaths}
	for _, tt := range []struct {
		name   string
		suites []SuiteRun
		d      domain.CommandGateDetails
		want   []domain.SuiteResult
	}{
		{"a suite fails, the next did not run, one is skipped",
			[]SuiteRun{run("lint", "o/r"), run("test", "o/r"), skipped},
			domain.CommandGateDetails{Commands: []domain.CommandResult{cmd("lint", "", "mise run lint", exit(2)), cmd("test", "", "mise run test", nil)}},
			[]domain.SuiteResult{{Name: "lint", Verdict: domain.SuiteFailed, Reason: "mise run lint exited 2"},
				{Name: "test", Verdict: domain.SuiteNotRun, Reason: "mise run test did not run"},
				{Name: "web", Verdict: domain.SuiteSkipped, Reason: SkipNoMatchingPaths}}},
		{"all pass",
			[]SuiteRun{run("lint", "o/r"), run("test", "o/r")},
			domain.CommandGateDetails{Commands: []domain.CommandResult{cmd("lint", "", "l", exit(0)), cmd("test", "", "t", exit(0))}},
			[]domain.SuiteResult{{Name: "lint", Verdict: domain.SuitePassed}, {Name: "test", Verdict: domain.SuitePassed}}},
		{"the gate could not run: every suite did not run, with the reason",
			[]SuiteRun{run("lint", "o/r")},
			domain.CommandGateDetails{Error: "checking out the commit failed: boom\nmore"},
			[]domain.SuiteResult{{Name: "lint", Verdict: domain.SuiteNotRun, Reason: "checking out the commit failed: boom"}}},
		{"a suite in two repositories: one failing repository fails it",
			[]SuiteRun{run("unit", "o/web"), run("unit", "o/mobile")},
			domain.CommandGateDetails{Commands: []domain.CommandResult{cmd("unit", "o/web", "t", exit(0)), cmd("unit", "o/mobile", "t", exit(1))}},
			[]domain.SuiteResult{{Name: "unit", Verdict: domain.SuiteFailed, Reason: "o/mobile: t exited 1"}}},
		{"a suite skipped in one repository and run in the other passes",
			[]SuiteRun{{Name: "unit", Repo: "o/web", Skip: SkipNoMatchingPaths}, run("unit", "o/mobile")},
			domain.CommandGateDetails{Commands: []domain.CommandResult{cmd("unit", "o/mobile", "t", exit(0))}},
			[]domain.SuiteResult{{Name: "unit", Verdict: domain.SuitePassed}}},
		{"a repository whose checkout failed is named in the reason",
			[]SuiteRun{run("unit", "o/web"), run("unit", "o/mobile")},
			domain.CommandGateDetails{Error: "o/mobile: no toolchain", Commands: []domain.CommandResult{cmd("unit", "o/web", "t", exit(0))}},
			[]domain.SuiteResult{{Name: "unit", Verdict: domain.SuiteNotRun, Reason: "no toolchain"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := suiteResults(tt.suites, tt.d); !slices.Equal(got, tt.want) {
				t.Errorf("results = %+v\nwant      %+v", got, tt.want)
			}
		})
	}
}

func TestSuiteDeadlineSumsTheSuitesOwnTimeouts(t *testing.T) {
	m := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	for _, tt := range []struct {
		name   string
		suites []SuiteRun
		want   time.Duration
	}{
		{"every suite has one", []SuiteRun{{Timeout: m(10)}, {Timeout: m(20)}}, m(30)},
		{"a skipped suite adds nothing", []SuiteRun{{Timeout: m(10)}, {Skip: SkipNoMatchingPaths}}, m(10)},
		{"one without leaves the gate's", []SuiteRun{{Timeout: m(10)}, {}}, 0},
		{"no suites", nil, 0},
	} {
		if got := SuiteDeadline(tt.suites); got != tt.want {
			t.Errorf("%s: deadline = %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestSuiteServices(t *testing.T) {
	for _, tt := range []struct {
		name    string
		suites  []SuiteRun
		want    []string
		wantAll bool
	}{
		{"one wants all", []SuiteRun{{Services: []string{"postgres"}}, {}}, nil, true},
		{"the union", []SuiteRun{{Services: []string{"postgres"}}, {Services: []string{"redis", "postgres"}}}, []string{"postgres", "redis"}, false},
		{"none", []SuiteRun{{Services: []string{}}}, nil, false},
	} {
		got, all := suiteServices(tt.suites)
		if !slices.Equal(got, tt.want) || all != tt.wantAll {
			t.Errorf("%s: %v, %v; want %v, %v", tt.name, got, all, tt.want, tt.wantAll)
		}
	}
}
