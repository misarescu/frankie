package verifymap

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

type fakeRepo struct{ files map[string]string }

func (fakeRepo) ResolveRef(context.Context, string, string) (string, error) { return "sha", nil }

func (r fakeRepo) FileAt(_ context.Context, _, path, _ string) ([]byte, bool, error) {
	v, ok := r.files[path]
	return []byte(v), ok, nil
}

type fakeSchedules struct {
	fired map[string]time.Time
	sets  int
}

func (f *fakeSchedules) VerifyScheduleFired(_ context.Context, _ uuid.UUID, target string, kind store.VerifyScheduleKind) (time.Time, error) {
	return f.fired[target+"/"+string(kind)], nil
}

func (f *fakeSchedules) SetVerifyScheduleFired(_ context.Context, _ uuid.UUID, target string, kind store.VerifyScheduleKind, at time.Time) error {
	f.fired[target+"/"+string(kind)] = at
	f.sets++
	return nil
}

const pollerConfig = "verify:\n  targets:\n    - name: staging\n      url: https://stage.example.com\n"

type pollerFx struct {
	p     *Poller
	sched *fakeSchedules
	is    *fakeIssues
	wr    *fakeWriter
	now   time.Time
}

func newPollerFx(files map[string]string) *pollerFx {
	f := &pollerFx{sched: &fakeSchedules{fired: map[string]time.Time{}}, is: &fakeIssues{}, wr: &fakeWriter{},
		now: time.Date(2026, 12, 7, 6, 0, 30, 0, time.UTC)} // a Monday, just after the weekly slot
	project := Project{ID: uuid.New(), Repo: "acme/web", BaseBranch: "main"}
	f.p = &Poller{Schedules: f.sched, Service: &Service{Issues: f.is, Writer: f.wr}, Repo: fakeRepo{files: files}, Interval: time.Minute,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return f.now },
		ListProjects: func(context.Context) ([]Project, error) { return []Project{project}, nil }}
	return f
}

var mappedFiles = map[string]string{".factory/config.yaml": pollerConfig, ".factory/verify/README.md": "# map"}

const maintainKey = "/maintain"

// M20, D251: the first time the poller sees a project it only records, so
// turning Verify on does not open an issue at once.
func TestPollerFirstSightingRecordsOnly_M20(t *testing.T) {
	f := newPollerFx(mappedFiles)
	if err := f.p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !f.sched.fired[maintainKey].Equal(f.now) || len(f.wr.wrote) != 0 {
		t.Errorf("fired %v, wrote %d issues", f.sched.fired, len(f.wr.wrote))
	}
}

// A slot that came due writes one verify-maintain issue, however many slots
// were missed, and is recorded before the issue is written.
func TestPollerFiresADueSlotOnce_M20(t *testing.T) {
	f := newPollerFx(mappedFiles)
	f.sched.fired[maintainKey] = f.now.AddDate(0, 0, -23) // three weekly slots ago
	if err := f.p.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.wr.wrote) != 1 || f.wr.wrote[0].Title != KindMaintain.Title() || f.wr.wrote[0].CreatedBy != By {
		t.Fatalf("wrote %+v", f.wr.wrote)
	}
	if !f.sched.fired[maintainKey].Equal(f.now) {
		t.Errorf("recorded %v, want now", f.sched.fired[maintainKey])
	}
	if err := f.p.Poll(t.Context()); err != nil || len(f.wr.wrote) != 1 {
		t.Errorf("the next pass wrote again: %v, %d issues", err, len(f.wr.wrote))
	}
}

// Nothing is written before the slot, without a map, without targets, with the
// schedule off, or while a maintenance issue is open; the slot is spent anyway
// when it came due, so a pass does not retry every five minutes.
func TestPollerSkips_M20(t *testing.T) {
	due := func(f *pollerFx) { f.sched.fired[maintainKey] = f.now.AddDate(0, 0, -8) }
	for name, tc := range map[string]struct {
		files map[string]string
		setup func(*pollerFx)
	}{
		"before the slot": {mappedFiles, func(f *pollerFx) { f.sched.fired[maintainKey] = f.now.Add(-time.Second) }},
		"no map yet":      {map[string]string{".factory/config.yaml": pollerConfig}, due},
		"no targets":      {map[string]string{".factory/config.yaml": "stages: []\n", ".factory/verify/README.md": "x"}, due},
		"no config":       {map[string]string{}, due},
		"schedule off":    {map[string]string{".factory/config.yaml": pollerConfig + "  maintain:\n    schedule: \"\"\n"}, due},
		"one is open": {mappedFiles, func(f *pollerFx) {
			due(f)
			f.is.issues = []store.IssueSummary{summary("gc-3", domain.IssueAwaitingHuman, domain.LabelVerifyMaintain)}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPollerFx(tc.files)
			tc.setup(f)
			if err := f.p.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(f.wr.wrote) != 0 {
				t.Errorf("wrote %+v", f.wr.wrote)
			}
		})
	}
}

// A failure to write is reported, and the slot stays spent.
func TestPollerWriteFailure_M20(t *testing.T) {
	f := newPollerFx(mappedFiles)
	f.sched.fired[maintainKey] = f.now.AddDate(0, 0, -8)
	f.wr.err = errors.New("tracker unavailable")
	if err := f.p.Poll(t.Context()); err == nil {
		t.Error("a failed write was not reported")
	}
	if !f.sched.fired[maintainKey].Equal(f.now) {
		t.Errorf("recorded %v, want the slot spent", f.sched.fired[maintainKey])
	}
}
