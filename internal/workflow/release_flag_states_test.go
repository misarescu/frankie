package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// flagStatesFixture releases a commit with flag new-ui through a staging stage
// that has a flag driver, and a production stage. What the flag Activities and
// the verification do is up to the test; every call is in f.calls, the
// verification with its flag state.
type flagStatesFixture struct {
	*releaseFixture
	flagStates []string // the state each flag Activity got back, in order
	publish    func() error
	promote    func() error
	await      func(call int) activities.StageStatus
	rollback   func() error
	awaits     int
	// failIn is the flag state whose verification fails ("" none).
	failIn string
	// inconclusiveIn is the flag state whose verification cannot judge.
	inconclusiveIn string
}

func newFlagStatesFixture(t *testing.T, keys []string, mod func(*flagStatesFixture)) *flagStatesFixture {
	t.Helper()
	g := &flagStatesFixture{}
	if mod != nil {
		mod(g)
	}
	g.releaseFixture = newReleaseFixture(t, func(f *releaseFixture) {
		f.plan = func(sha string) activities.ReleasePlan {
			st := stagingStage
			st.Flags = &activities.ReleaseStageFlags{Driver: "flagd", Config: []byte(`{"path":"flags.json"}`), Keys: keys}
			return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{st, prodStage}, Flags: keys, Status: domain.ReleaseInProgress}
		}
		f.verify = func(req activities.StageRequest) activities.Verification {
			switch req.FlagState {
			case g.failIn:
				if g.failIn != "" {
					return activities.Verification{Summary: "1 of 12 tests failed: Books/new-ui",
						Failures: []activities.TestFailure{{Test: "Books/new-ui", IssueKeys: []string{"gc-70"}}}}
				}
			case g.inconclusiveIn:
				if g.inconclusiveIn != "" {
					return activities.Verification{Inconclusive: true, Summary: "no results"}
				}
			}
			return activities.Verification{Passed: true}
		}
	})
	a := &activities.Activities{}
	e := g.env
	flag := func(op string) func(context.Context, activities.StageRequest) (string, error) {
		return func(_ context.Context, req activities.StageRequest) (string, error) {
			g.calls = append(g.calls, op+" "+req.Stage.Name)
			return op, nil
		}
	}
	state := func(op string, fail func() error) func(context.Context, activities.StageRequest) (json.RawMessage, error) {
		return func(ctx context.Context, req activities.StageRequest) (json.RawMessage, error) {
			_, _ = flag(op)(ctx, req)
			// The state each Activity returns is the next one's input.
			g.flagStates = append(g.flagStates, string(req.FlagDriverState))
			if fail != nil {
				if err := fail(); err != nil {
					return nil, err
				}
			}
			return json.RawMessage(`{"after":"` + op + `"}`), nil
		}
	}
	e.OnActivity(a.PublishStageFlags, mock.Anything, mock.Anything).Return(state("flags-publish", g.publish))
	e.OnActivity(a.PromoteStageFlags, mock.Anything, mock.Anything).Return(state("flags-promote", g.promote))
	e.OnActivity(a.RollbackStageFlags, mock.Anything, mock.Anything).Return(state("flags-rollback", g.rollback))
	e.OnActivity(a.AwaitStageFlags, mock.Anything, mock.Anything).Return(func(_ context.Context, req activities.StageRequest) (activities.StageStatus, error) {
		g.calls = append(g.calls, "flags-await "+req.Stage.Name)
		g.awaits++
		if g.await != nil {
			return g.await(g.awaits), nil
		}
		return activities.StageStatus{Ready: true}, nil
	})
	return g
}

// M13, D162: a stage with flags publishes the release's flags, verifies with
// them off, turns them on and verifies again; the flags stay on.
func TestReleaseVerifiesBothFlagStates(t *testing.T) {
	var states []string
	g := newFlagStatesFixture(t, []string{"new-ui"}, nil)
	g.verifyHook(&states)
	g.run(t, shaA)
	want := []string{"prepare " + shaA,
		"start staging", "publish staging", "await staging",
		"flags-publish staging", "flags-await staging", "verify staging",
		"flags-promote staging", "flags-await staging", "verify staging",
		"start production", "publish production", "await production", "verify production"}
	if !slices.Equal(g.calls, want) {
		t.Errorf("calls = %v, want %v", g.calls, want)
	}
	if !slices.Equal(states, []string{"off", "on", ""}) {
		t.Errorf("verification flag states = %q, want off, on, then none for production", states)
	}
	// The flag driver's state goes from one Activity to the next.
	if !slices.Equal(g.flagStates, []string{"", `{"after":"flags-publish"}`}) {
		t.Errorf("flag driver states passed = %q", g.flagStates)
	}
	if len(g.finished) != 1 || g.finished[0].Status != domain.ReleaseSucceeded || len(g.reported) != 0 {
		t.Errorf("finished %+v, reported %+v; want a succeeded release", g.finished, g.reported)
	}
}

// verifyHook records each verification's flag state, after the fixture's own.
func (g *flagStatesFixture) verifyHook(states *[]string) {
	inner := g.verify
	g.verify = func(req activities.StageRequest) activities.Verification {
		*states = append(*states, req.FlagState)
		return inner(req)
	}
}

// Without flags in the release, or without flags on the stage, nothing changes:
// the stage is verified once and no flag Activity runs.
func TestReleaseWithoutFlagsVerifiesOnce(t *testing.T) {
	// A stage with a flag driver, a release without flags.
	g := newFlagStatesFixture(t, nil, nil)
	g.run(t, shaA)
	if slices.ContainsFunc(g.calls, func(c string) bool { return strings.HasPrefix(c, "flags-") }) {
		t.Errorf("calls = %v, want no flag Activity", g.calls)
	}
	if n := countOf(g.calls, "verify staging"); n != 1 {
		t.Errorf("staging verified %d times, want once", n)
	}
	// A release with flags through a stage that has no flag driver: as before.
	f := newReleaseFixture(t, func(f *releaseFixture) {
		f.plan = func(sha string) activities.ReleasePlan {
			return activities.ReleasePlan{ReleaseID: "rel-" + sha, Stages: []activities.ReleaseStage{stagingStage}, Flags: []string{"new-ui"}}
		}
	})
	f.run(t, shaA)
	if !slices.Equal(f.calls, []string{"prepare " + shaA, "start staging", "publish staging", "await staging", "verify staging"}) {
		t.Errorf("calls = %v, want the stage verified once", f.calls)
	}
}

func countOf(s []string, v string) int {
	n := 0
	for _, x := range s {
		if x == v {
			n++
		}
	}
	return n
}

// M13, D162: either state failing fails the stage as a failed verification
// does: the flags and the stage are rolled back, the bug issue names the state.
func TestReleaseFlagStateVerificationFails(t *testing.T) {
	for _, tc := range []struct {
		failIn    string
		wantCalls []string
	}{
		{"off", []string{"flags-publish staging", "flags-await staging", "verify staging", "flags-rollback staging", "rollback staging"}},
		{"on", []string{"flags-publish staging", "flags-await staging", "verify staging", "flags-promote staging", "flags-await staging", "verify staging", "flags-rollback staging", "rollback staging"}},
	} {
		t.Run(tc.failIn, func(t *testing.T) {
			g := newFlagStatesFixture(t, []string{"new-ui"}, func(g *flagStatesFixture) { g.failIn = tc.failIn })
			g.run(t, shaA)
			want := append([]string{"prepare " + shaA, "start staging", "publish staging", "await staging"}, tc.wantCalls...)
			if !slices.Equal(g.calls, want) {
				t.Errorf("calls = %v, want %v", g.calls, want)
			}
			reason := "staging: verification failed with the flags " + tc.failIn + ": 1 of 12 tests failed: Books/new-ui"
			if len(g.finished) != 1 || g.finished[0].Status != domain.ReleaseRolledBack || g.finished[0].Reason != reason {
				t.Errorf("finished = %+v, want rolled back: %s", g.finished, reason)
			}
			if len(g.reported) != 1 || g.reported[0].Verification.Failures[0].IssueKeys[0] != "gc-70" ||
				!strings.HasPrefix(g.reported[0].Verification.Summary, "with the flags "+tc.failIn+": ") || !g.reported[0].RolledBack {
				t.Errorf("reported = %+v, want a bug issue that says the flags were %s", g.reported, tc.failIn)
			}
			// The rollback gets the state the flag driver last returned.
			if got := g.flagStates[len(g.flagStates)-1]; !strings.Contains(got, "after") {
				t.Errorf("flags rolled back from state %q", got)
			}
		})
	}
}

// An inconclusive verification of a flag state fails the stage without a bug.
func TestReleaseFlagStateVerificationInconclusive(t *testing.T) {
	g := newFlagStatesFixture(t, []string{"new-ui"}, func(g *flagStatesFixture) { g.inconclusiveIn = "on" })
	g.run(t, shaA)
	if len(g.reported) != 0 || len(g.finished) != 1 ||
		g.finished[0].Reason != "staging: verification could not judge the release with the flags on: no results" {
		t.Errorf("finished %+v, reported %+v; want a stage failure, no bug", g.finished, g.reported)
	}
}

// M13, D162: a failure to change the flags is the stage's, not a failed
// verification: no bug issue, and the stage is rolled back.
func TestReleaseFlagChangeFails(t *testing.T) {
	tests := []struct {
		name       string
		mod        func(*flagStatesFixture)
		wantReason string
		wantCalls  []string
	}{
		{"publish", func(g *flagStatesFixture) {
			g.publish = func() error { return temporal.NewNonRetryableApplicationError("commit refused", "driver", nil) }
		},
			"staging: publishing the flags failed: ", []string{"flags-publish staging", "rollback staging"}},
		{"never served", func(g *flagStatesFixture) {
			g.await = func(int) activities.StageStatus { return activities.StageStatus{Reason: "flagd does not serve new-ui"} }
		}, "staging: flagd does not serve new-ui", []string{"flags-publish staging", "flags-await staging", "flags-rollback staging", "rollback staging"}},
		{"promote", func(g *flagStatesFixture) {
			g.promote = func() error { return temporal.NewNonRetryableApplicationError("commit refused", "driver", nil) }
		},
			"staging: turning the flags on failed: ", []string{"flags-publish staging", "flags-await staging", "verify staging", "flags-promote staging", "flags-rollback staging", "rollback staging"}},
		{"not served on", func(g *flagStatesFixture) {
			g.await = func(n int) activities.StageStatus {
				if n == 2 {
					return activities.StageStatus{Reason: "flagd does not serve new-ui on"}
				}
				return activities.StageStatus{Ready: true}
			}
		}, "staging: flagd does not serve new-ui on", []string{"flags-publish staging", "flags-await staging", "verify staging", "flags-promote staging", "flags-await staging", "flags-rollback staging", "rollback staging"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := newFlagStatesFixture(t, []string{"new-ui"}, tc.mod)
			g.run(t, shaA)
			// A publish that failed returned no state: there is nothing to put back.
			want := append([]string{"prepare " + shaA, "start staging", "publish staging", "await staging"}, tc.wantCalls...)
			if !slices.Equal(g.calls, want) {
				t.Errorf("calls = %v, want %v", g.calls, want)
			}
			if len(g.finished) != 1 || g.finished[0].Status != domain.ReleaseRolledBack || !strings.HasPrefix(g.finished[0].Reason, tc.wantReason) {
				t.Errorf("finished = %+v, want rolled back: %s", g.finished, tc.wantReason)
			}
			if len(g.reported) != 0 {
				t.Errorf("reported = %+v, want no bug issue for a stage failure", g.reported)
			}
		})
	}
}

// A flag rollback that fails is said in the reason, and the stage is rolled
// back all the same.
func TestReleaseFlagRollbackFails(t *testing.T) {
	g := newFlagStatesFixture(t, []string{"new-ui"}, func(g *flagStatesFixture) {
		g.failIn = "off"
		g.rollback = func() error { return temporal.NewNonRetryableApplicationError("new-ui moved on", "driver", nil) }
	})
	g.run(t, shaA)
	if !slices.Contains(g.calls, "rollback staging") || len(g.finished) != 1 || g.finished[0].Status != domain.ReleaseRolledBack ||
		!strings.Contains(g.finished[0].Reason, "rolling back the flags failed: ") || !strings.Contains(g.finished[0].Reason, "new-ui moved on") {
		t.Errorf("calls %v, finished %+v; want the stage rolled back with the flag failure said", g.calls, g.finished)
	}
}

// M13, D161 + D162: a release with flags passes staging (verified with the
// flags off, then on), then production, then the progressive stage, which
// publishes the flags and starts a rollout of them; the release does not wait.
func TestReleaseFlagStatesThenProgressiveRollout(t *testing.T) {
	keys := []string{"new-ui"}
	var states []string
	g := newFlagStatesFixture(t, keys, nil)
	g.verifyHook(&states)
	flagPlan := g.plan
	g.plan = func(sha string) activities.ReleasePlan {
		p := flagPlan(sha)
		p.Stages = append(p.Stages, rolloutStage)
		return p
	}
	g.run(t, shaA)
	want := []string{"prepare " + shaA,
		"start staging", "publish staging", "await staging",
		"flags-publish staging", "flags-await staging", "verify staging",
		"flags-promote staging", "flags-await staging", "verify staging",
		"start production", "publish production", "await production", "verify production",
		"start rollout", "publish rollout", "await rollout", "rollouts rollout", "verify rollout"}
	if !slices.Equal(g.calls, want) {
		t.Errorf("calls = %v, want %v", g.calls, want)
	}
	if !slices.Equal(states, []string{"off", "on", "", ""}) {
		t.Errorf("verification flag states = %q, want off, on, then none for production and rollout", states)
	}
	if len(g.rollouts) != 1 || !slices.Equal(g.rollouts[0].Flags, keys) || g.rollouts[0].Stage.Name != "rollout" {
		t.Errorf("rollouts = %+v, want one rollout of new-ui at the rollout stage", g.rollouts)
	}
	if len(g.finished) != 1 || g.finished[0].Status != domain.ReleaseSucceeded || len(g.reported) != 0 {
		t.Errorf("finished %+v, reported %+v; want a succeeded release", g.finished, g.reported)
	}
}

// M20, D244: a stage that verifies with a named suite verifies a release with
// flags in both flag states, as the suite e2e does.
func TestReleaseVerifiesBothFlagStatesWithANamedSuite(t *testing.T) {
	old := stagingStage
	stagingStage.Verify, stagingStage.VerifySuite = "suite", "api:e2e"
	t.Cleanup(func() { stagingStage = old })
	var states []string
	g := newFlagStatesFixture(t, []string{"new-ui"}, nil)
	g.verifyHook(&states)
	g.run(t, shaA)
	if !slices.Equal(states, []string{"off", "on", ""}) {
		t.Errorf("verification flag states = %q, want off, on, then none for production", states)
	}
}
