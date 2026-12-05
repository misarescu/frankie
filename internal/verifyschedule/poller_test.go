package verifyschedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

type fakeStore struct {
	fired map[string]time.Time
}

func (f *fakeStore) VerifyScheduleFired(_ context.Context, _ uuid.UUID, target string, _ store.VerifyScheduleKind) (time.Time, error) {
	return f.fired[target], nil
}

func (f *fakeStore) SetVerifyScheduleFired(_ context.Context, _ uuid.UUID, target string, _ store.VerifyScheduleKind, at time.Time) error {
	f.fired[target] = at
	return nil
}

type fakeFiles map[string]string

func (f fakeFiles) FileAt(_ context.Context, repo, _, _ string) ([]byte, bool, error) {
	v, ok := f[repo]
	if v == "error" {
		return nil, false, errors.New("git host down")
	}
	return []byte(v), ok, nil
}

type fakeStarter struct {
	starts []activities.VerifyStart
	err    error
}

func (f *fakeStarter) Start(_ context.Context, in activities.VerifyStart) (uuid.UUID, error) {
	if f.err != nil {
		return uuid.Nil, f.err
	}
	f.starts = append(f.starts, in)
	return uuid.New(), nil
}

const nightly = `
verify:
  targets:
    - name: staging
      url: https://stg.example.com
      schedule: "0 3 * * *"
`

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func oneProject(repo string) func(context.Context) ([]Project, error) {
	return func(context.Context) ([]Project, error) {
		return []Project{{ID: uuid.New(), Repo: repo, BaseBranch: "main"}}, nil
	}
}

// M20, D250: the schedule poller starts a target once per due slot, never for
// a slot before it first saw the schedule, and skips what is busy.
func TestPollerFiresDueSlots(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	tests := []struct {
		name       string
		last       time.Time
		now        time.Time
		startErr   error
		wantStarts int
		wantFired  time.Time
	}{
		{"first sighting records now and starts nothing", time.Time{}, at("2026-12-05 10:00"), nil, 0, at("2026-12-05 10:00")},
		{"due", at("2026-12-05 02:00"), at("2026-12-05 03:02"), nil, 1, at("2026-12-05 03:02")},
		{"not due", at("2026-12-05 03:02"), at("2026-12-05 12:00"), nil, 0, at("2026-12-05 03:02")},
		{"missed several slots fires once", at("2026-12-01 03:02"), at("2026-12-05 12:00"), nil, 1, at("2026-12-05 12:00")},
		{"an active run skips the slot and records it", at("2026-12-04 03:02"), at("2026-12-05 03:05"),
			fmt.Errorf("%w: run x", activities.ErrVerifyTargetBusy), 0, at("2026-12-05 03:05")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeStore{fired: map[string]time.Time{}}
			if !tc.last.IsZero() {
				st.fired["staging"] = tc.last
			}
			starter := &fakeStarter{err: tc.startErr}
			p := &Poller{Store: st, Files: fakeFiles{"o/r": nightly}, Starter: starter, Log: discard(),
				Now: func() time.Time { return tc.now }, ListProjects: oneProject("o/r")}
			if err := p.Poll(t.Context()); err != nil {
				t.Fatalf("Poll: %v", err)
			}
			if len(starter.starts) != tc.wantStarts {
				t.Fatalf("starts = %+v, want %d", starter.starts, tc.wantStarts)
			}
			if got := st.fired["staging"]; !got.Equal(tc.wantFired) {
				t.Errorf("last fired = %v, want %v", got, tc.wantFired)
			}
			for _, s := range starter.starts {
				if s.Trigger != domain.VerifyTriggerSchedule || s.By != "" || s.Target != "staging" {
					t.Errorf("start = %+v, want trigger schedule, no person", s)
				}
			}
			// The same slot never starts twice.
			if err := p.Poll(t.Context()); err != nil {
				t.Fatalf("second Poll: %v", err)
			}
			if len(starter.starts) != tc.wantStarts {
				t.Errorf("a second poll started again: %+v", starter.starts)
			}
		})
	}
}

// One project's unreadable config does not stop the others.
func TestPollerOneProjectsErrorKeepsTheRest(t *testing.T) {
	st := &fakeStore{fired: map[string]time.Time{"staging": time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)}}
	starter := &fakeStarter{}
	p := &Poller{Store: st, Files: fakeFiles{"o/bad": "error", "o/r": nightly}, Starter: starter, Log: discard(),
		Now: func() time.Time { return time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC) },
		ListProjects: func(context.Context) ([]Project, error) {
			return []Project{{ID: uuid.New(), Repo: "o/bad", BaseBranch: "main"}, {ID: uuid.New(), Repo: "o/r", BaseBranch: "main"}}, nil
		}}
	if err := p.Poll(t.Context()); err == nil {
		t.Error("Poll reported no error for the unreadable config")
	}
	if len(starter.starts) != 1 {
		t.Errorf("starts = %+v, want the readable project's one", starter.starts)
	}
}

// A start that fails for another reason than a busy target is reported.
func TestPollerReportsStartFailure(t *testing.T) {
	st := &fakeStore{fired: map[string]time.Time{"staging": time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)}}
	p := &Poller{Store: st, Files: fakeFiles{"o/r": nightly}, Starter: &fakeStarter{err: errors.New("temporal down")}, Log: discard(),
		Now: func() time.Time { return time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC) }, ListProjects: oneProject("o/r")}
	if err := p.Poll(t.Context()); err == nil {
		t.Error("Poll hid a failed start")
	}
}
