package activities

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/hints"
)

// ciServer answers check runs from a sequence of answers, one per read; the
// last one repeats. Each answer is the check runs JSON array.
func ciServer(t *testing.T, answers ...string) *github.Client {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			mu.Lock()
			a := answers[min(n, len(answers)-1)]
			n++
			mu.Unlock()
			var runs []json.RawMessage
			_ = json.Unmarshal([]byte(a), &runs)
			_, _ = fmt.Fprintf(w, `{"total_count":%d,"check_runs":%s}`, len(runs), a)
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = io.WriteString(w, `{"statuses":[]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/jobs/7/logs"):
			_, _ = io.WriteString(w, ciFailedLog)
		case strings.HasSuffix(r.URL.Path, "/actions/jobs/8/logs"):
			http.Error(w, "logs expired", http.StatusGone)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return github.NewClient("pat", srv.URL)
}

const (
	ciRunning = `[{"name":"test","status":"in_progress"}]`
	ciPassed  = `[{"name":"test","status":"completed","conclusion":"success"},{"name":"lint","status":"completed","conclusion":"success"}]`
	ciFailed  = `[{"id":7,"name":"test","status":"completed","conclusion":"failure","html_url":"https://ci/1","output":{"title":"2 tests failed"}},{"id":9,"name":"lint","status":"completed","conclusion":"success"}]`
	// ciFailedLog is the failed job's log: the coder sees why (D120).
	ciFailedLog = "2026-11-17T10:00:00.0Z ##[group]Run make test\n2026-11-17T10:00:01.0Z --- FAIL: TestShelves\n" +
		"2026-11-17T10:00:01.1Z     no such column: rating\n2026-11-17T10:00:02.0Z ##[error]Process completed with exit code 2.\n"
	// ciTwoFailed has two failed checks with logs.
	ciTwoFailed = `[{"id":7,"name":"test","status":"completed","conclusion":"failure"},{"id":7,"name":"e2e","status":"completed","conclusion":"failure"}]`
	// ciFailedNoLog is a failed check whose log GitHub no longer serves.
	ciFailedNoLog = `[{"id":8,"name":"test","status":"completed","conclusion":"failure","html_url":"https://ci/1"}]`
)

func (f *queueFixture) awaitChecks(t *testing.T, gh *github.Client, timeout time.Duration) (GateOutcome, string) {
	t.Helper()
	return f.awaitChecksWith(t, gh, timeout, domain.CILogLimits{})
}

func (f *queueFixture) awaitChecksWith(t *testing.T, gh *github.Client, timeout time.Duration, logs domain.CILogLimits) (GateOutcome, string) {
	t.Helper()
	f.a.GitHub = gh
	id := f.step(t, "merge-ci", domain.StepGate)
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitProviderChecks, ProviderChecksRequest{Issue: f.in, StepRunID: id, HeadSHA: queuedHead,
		Timeout: timeout, Grace: 30 * time.Millisecond, Poll: 5 * time.Millisecond, Logs: logs})
	if err != nil {
		t.Fatalf("AwaitProviderChecks: %v", err)
	}
	var out GateOutcome
	_ = v.Get(&out)
	return out, id
}

// M6 (D90): the queue merges only once the repo's own CI passed on the commit.
func TestAwaitProviderChecks(t *testing.T) {
	tests := []struct {
		name         string
		answers      []string
		wantPassed   bool
		inconclusive bool
		summary      string
		status       domain.ExecStatus
	}{
		{"waits while CI runs, then passes", []string{ciRunning, ciRunning, ciPassed}, true, false, "the repo's CI passed (2 checks)", domain.ExecSucceeded},
		{"a failed check fails", []string{ciRunning, ciFailed}, false, false, "the repo's CI failed: test", domain.ExecFailed},
		{"a repo without CI passes after the grace period", []string{`[]`}, true, false, "the repo has no CI checks on this commit", domain.ExecSucceeded},
		{"CI that never finishes is inconclusive", []string{ciRunning}, false, true, "the repo's CI did not finish within 60ms", domain.ExecFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newQueueActivityFixture(t)
			out, id := f.awaitChecks(t, ciServer(t, tt.answers...), 60*time.Millisecond)
			if out.Passed != tt.wantPassed || out.Inconclusive != tt.inconclusive || out.Summary != tt.summary {
				t.Fatalf("outcome = %+v", out)
			}
			step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(id))
			if step.Status != tt.status || step.CommitSHA != queuedHead {
				t.Errorf("step %s at %q", step.Status, step.CommitSHA)
			}
			results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
			var d domain.ProviderChecksDetails
			if len(results) != 1 || results[0].Type != domain.GateProviderChecks || json.Unmarshal(results[0].Details, &d) != nil || d.SHA != queuedHead {
				t.Fatalf("results = %+v", results)
			}
			// A retry of the finished step reports what was recorded.
			v, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitProviderChecks, ProviderChecksRequest{Issue: f.in, StepRunID: id, HeadSHA: queuedHead})
			if err != nil {
				t.Fatal(err)
			}
			var again GateOutcome
			_ = v.Get(&again)
			if again.Passed != out.Passed || again.Summary != out.Summary {
				t.Errorf("retry = %+v, want %+v", again, out)
			}
		})
	}
}

// The coder learns which check failed, why, where to read it and, M7 (D120),
// how its log ends, which the run's gate result keeps too.
func TestAwaitProviderChecksFeedback(t *testing.T) {
	f := newQueueActivityFixture(t)
	out, _ := f.awaitChecks(t, ciServer(t, ciFailed), time.Second)
	log := "Run make test\n--- FAIL: TestShelves\n    no such column: rating\nError: Process completed with exit code 2."
	for _, want := range []string{"- test: 2 tests failed (https://ci/1)", "  The end of its log:\n```\n" + log + "\n```\n", "Reproduce it"} {
		if !strings.Contains(out.Feedback, want) {
			t.Errorf("feedback lacks %q:\n%s", want, out.Feedback)
		}
	}
	if strings.Contains(out.Feedback, "lint") {
		t.Errorf("a passed check is in the feedback:\n%s", out.Feedback)
	}
	results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
	var d domain.ProviderChecksDetails
	if len(results) != 1 || json.Unmarshal(results[0].Details, &d) != nil || len(d.Checks) != 2 || d.Checks[0].Log != log || d.Checks[1].Log != "" {
		t.Errorf("recorded checks = %+v", d.Checks)
	}
}

// M12 (D158): a preview check sets the frankie/preview status pending on the
// head it waits for, so it leaves that status out of the wait; without that it
// would wait for itself. Another status stays in the wait.
func TestAwaitProviderChecksIgnore(t *testing.T) {
	status := func(statuses string) *github.Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/check-runs"):
				_, _ = io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
			case strings.HasSuffix(r.URL.Path, "/status"):
				_, _ = io.WriteString(w, `{"statuses":`+statuses+`}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		return github.NewClient("pat", srv.URL)
	}
	own := `[{"context":"frankie/preview","state":"pending"}]`
	for _, tt := range []struct {
		name     string
		statuses string
		ignore   []string
		passed   bool
		inconcl  bool
		summary  string
	}{
		{"its own pending status is not CI", own, []string{domain.PreviewStatusContext}, true, false, "the repo has no CI checks on this commit"},
		// Since M20 (D243) every frankie/ context is left out, so the caller need not ask.
		{"it does not wait for itself without being told", own, nil, true, false, "the repo has no CI checks on this commit"},
		// M20 (D243): every frankie/ context is Frankie's own, whatever the caller ignores.
		{"a suite's pending status is not CI", `[{"context":"frankie/backend:unit","state":"pending"}]`, nil, true, false, "the repo has no CI checks on this commit"},
		{"a suite's failed status is not CI", `[{"context":"frankie/lint","state":"failure"}]`, nil, true, false, "the repo has no CI checks on this commit"},
		{"another pending status is waited for", `[{"context":"ci/legacy","state":"pending"}]`, []string{domain.PreviewStatusContext}, false, true, "the repo's CI did not finish within 60ms"},
		{"a failed status is still failed", `[{"context":"frankie/preview","state":"pending"},{"context":"ci/legacy","state":"failure"}]`, []string{domain.PreviewStatusContext}, false, false, "the repo's CI failed: ci/legacy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newQueueActivityFixture(t)
			f.a.GitHub = status(tt.statuses)
			id := f.step(t, "ci", domain.StepGate)
			v, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitProviderChecks, ProviderChecksRequest{Issue: f.in, StepRunID: id, HeadSHA: queuedHead,
				Timeout: 60 * time.Millisecond, Grace: 30 * time.Millisecond, Poll: 5 * time.Millisecond, Ignore: tt.ignore})
			if err != nil {
				t.Fatal(err)
			}
			var out GateOutcome
			_ = v.Get(&out)
			if out.Passed != tt.passed || out.Inconclusive != tt.inconcl || out.Summary != tt.summary {
				t.Errorf("outcome = %+v", out)
			}
			results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
			var d domain.ProviderChecksDetails
			if len(results) != 1 || json.Unmarshal(results[0].Details, &d) != nil {
				t.Fatalf("results = %+v", results)
			}
			for _, c := range d.Checks {
				if slices.Contains(tt.ignore, c.Name) {
					t.Errorf("the recorded checks hold the ignored %s", c.Name)
				}
			}
		})
	}
}

// M7 (D120): a log that cannot be read leaves the feedback as it was, with
// the check's URL.
func TestAwaitProviderChecksUnreadableLog(t *testing.T) {
	f := newQueueActivityFixture(t)
	out, _ := f.awaitChecks(t, ciServer(t, ciFailedNoLog), time.Second)
	if out.Passed || !strings.Contains(out.Feedback, "- test (https://ci/1)\n") || strings.Contains(out.Feedback, "The end of its log") {
		t.Errorf("outcome = %+v", out)
	}
}

// M7 (D120): the project's limits bound the checks whose logs are read, and
// what is kept of each.
func TestAwaitProviderChecksLogLimits(t *testing.T) {
	f := newQueueActivityFixture(t)
	out, _ := f.awaitChecksWith(t, ciServer(t, ciTwoFailed), time.Second, domain.CILogLimits{Checks: 1, Lines: 1})
	if !strings.Contains(out.Feedback, "```\nRun make test\n... (2 lines left out)\nError: Process completed with exit code 2.\n```") ||
		strings.Count(out.Feedback, "The end of its log") != 1 {
		t.Errorf("feedback:\n%s", out.Feedback)
	}
}

// awaitWithPoll runs AwaitProviderChecks with a long poll interval, in the
// background, so a test can send hints while it sleeps.
func (f *queueFixture) awaitWithPoll(t *testing.T, gh *github.Client, poll time.Duration) <-chan GateOutcome {
	t.Helper()
	f.a.GitHub = gh
	id := f.step(t, "merge-ci", domain.StepGate)
	done := make(chan GateOutcome, 1)
	go func() {
		v, err := activityEnv(f.a).ExecuteActivity(f.a.AwaitProviderChecks, ProviderChecksRequest{Issue: f.in, StepRunID: id, HeadSHA: queuedHead,
			Timeout: time.Minute, Grace: time.Second, Poll: poll})
		if err != nil {
			t.Errorf("AwaitProviderChecks: %v", err)
		}
		var out GateOutcome
		if v != nil {
			_ = v.Get(&out)
		}
		done <- out
	}()
	return done
}

// D152, D155: a hint that CI changed on the commit cuts the wait short, so
// the gate does not wait out its poll interval.
func TestAwaitProviderChecksWakesOnAHint(t *testing.T) {
	f := newQueueActivityFixture(t)
	f.a.Hints = hints.NewBus()
	done := f.awaitWithPoll(t, ciServer(t, ciRunning, ciPassed), time.Hour)

	// Keep announcing until the activity, which subscribes as it starts, hears one.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(15 * time.Second)
	for {
		select {
		case out := <-done:
			if !out.Passed {
				t.Fatalf("outcome = %+v, want the CI that passed after the hint", out)
			}
			return
		case <-tick.C:
			f.a.Hints.Publish(domain.ProviderHint{Repo: f.in.Repo, Kind: domain.HintCI, SHA: queuedHead})
		case <-timeout:
			t.Fatal("the hint did not wake AwaitProviderChecks before its hour-long poll interval")
		}
	}
}

// A hint for another commit, another repository or another kind of change
// leaves the wait to its poll interval.
func TestAwaitProviderChecksIgnoresOtherHints(t *testing.T) {
	f := newQueueActivityFixture(t)
	f.a.Hints = hints.NewBus()
	const poll = 400 * time.Millisecond
	start := time.Now()
	done := f.awaitWithPoll(t, ciServer(t, ciRunning, ciPassed), poll)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case out := <-done:
			if !out.Passed {
				t.Fatalf("outcome = %+v", out)
			}
			if took := time.Since(start); took < poll {
				t.Errorf("finished in %s, before the poll interval %s: an unrelated hint woke it", took, poll)
			}
			return
		case <-tick.C:
			f.a.Hints.Publish(domain.ProviderHint{Repo: f.in.Repo, Kind: domain.HintCI, SHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
			f.a.Hints.Publish(domain.ProviderHint{Repo: "someone/else", Kind: domain.HintCI, SHA: queuedHead})
			f.a.Hints.Publish(domain.ProviderHint{Repo: f.in.Repo, Kind: domain.HintIssue, Number: 3})
		}
	}
}
