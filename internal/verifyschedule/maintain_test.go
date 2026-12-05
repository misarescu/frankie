package verifyschedule

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeMaintainer struct{ calls int }

func (f *fakeMaintainer) Maintain(context.Context, uuid.UUID, string, string) error {
	f.calls++
	return nil
}

// M20, D251: the map's maintenance follows the same rules as a target's: the
// first sighting records only (under target ""), a due slot is recorded and
// then maintained once, and a project with maintenance off is never asked.
func TestPollerMaintainsTheMap_M20(t *testing.T) {
	at := func(s string) time.Time {
		v, _ := time.Parse("2006-01-02 15:04", s)
		return v
	}
	const cfg = "verify:\n  targets:\n    - name: staging\n      url: https://stg.example.com\n"
	for name, tc := range map[string]struct {
		cfg   string
		last  time.Time
		calls int
	}{
		"first sighting": {cfg, time.Time{}, 0},
		"due":            {cfg, at("2026-11-30 06:00"), 1},
		"not due":        {cfg, at("2026-12-07 06:00"), 0},
		"off":            {cfg + "  maintain:\n    schedule: \"\"\n", at("2026-11-01 06:00"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			st := &fakeStore{fired: map[string]time.Time{}}
			if !tc.last.IsZero() {
				st.fired[""] = tc.last
			}
			m := &fakeMaintainer{}
			p := &Poller{Store: st, Files: fakeFiles{"acme/web": tc.cfg}, Starter: &fakeStarter{}, Maintainer: m, Log: discard(), ListProjects: oneProject("acme/web"),
				Now: func() time.Time { return at("2026-12-07 06:30") }}
			if err := p.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if m.calls != tc.calls {
				t.Errorf("maintained %d times, want %d", m.calls, tc.calls)
			}
			if tc.calls == 1 && !st.fired[""].Equal(at("2026-12-07 06:30")) {
				t.Errorf("recorded %v", st.fired[""])
			}
		})
	}
}
