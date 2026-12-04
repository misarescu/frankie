package flagcleanup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// fakeStore holds flags and issues in memory and applies the due rule of the
// real queries (store/flag_cleanup_test.go tests the SQL).
type fakeStore struct {
	days   int
	flags  []*domain.Flag
	issues map[uuid.UUID]domain.Issue
	// failSetRef makes recording a reference fail, as a crash would.
	failSetRef bool
}

func (s *fakeStore) ListFlagsDueCleanup(_ context.Context, _ uuid.UUID, now time.Time) ([]domain.Flag, error) {
	var out []domain.Flag
	for _, f := range s.flags {
		if f.State == domain.RolloutFull && f.AtFullSince != nil && f.CleanupIssueID == nil && f.CleanupIssueRef == "" &&
			!f.AtFullSince.AddDate(0, 0, s.days).After(now) {
			out = append(out, *f)
		}
	}
	return out, nil
}

func (s *fakeStore) ListFlagsAwaitingCleanupIssue(context.Context, uuid.UUID) ([]domain.Flag, error) {
	var out []domain.Flag
	for _, f := range s.flags {
		if f.CleanupIssueRef != "" && f.CleanupIssueID == nil {
			out = append(out, *f)
		}
	}
	return out, nil
}

func (s *fakeStore) flag(id uuid.UUID) *domain.Flag {
	for _, f := range s.flags {
		if f.ID == id {
			return f
		}
	}
	return nil
}

func (s *fakeStore) SetFlagCleanupRef(_ context.Context, id uuid.UUID, ref string) (domain.Flag, error) {
	if s.failSetRef {
		return domain.Flag{}, errors.New("database is gone")
	}
	f := s.flag(id)
	if f.CleanupIssueRef == "" {
		f.CleanupIssueRef = ref
	}
	return *f, nil
}

func (s *fakeStore) SetFlagCleanupIssue(_ context.Context, id, issueID uuid.UUID) (domain.Flag, error) {
	f := s.flag(id)
	if f.CleanupIssueID == nil {
		f.CleanupIssueID = &issueID
	}
	return *f, nil
}

func (s *fakeStore) GetIssue(_ context.Context, id uuid.UUID) (domain.Issue, error) {
	return s.issues[id], nil
}

func (s *fakeStore) GetIssueBySourceRef(_ context.Context, _ uuid.UUID, ref string) (domain.Issue, error) {
	for _, is := range s.issues {
		if is.SourceRef == ref {
			return is, nil
		}
	}
	return domain.Issue{}, fmt.Errorf("get issue: %w", store.ErrNotFound)
}

// fakeSource keeps the issues opened on the provider.
type fakeSource struct {
	trackertest.Base
	issues  []domain.ExternalIssue
	created []domain.NewExternalIssue
	listed  int
	err     error
}

func (s *fakeSource) List(_ context.Context, q tracker.Query) ([]domain.ExternalIssue, error) {
	s.listed++
	var out []domain.ExternalIssue
	for _, is := range s.issues {
		if slices.Contains(is.Labels, q.Label) {
			out = append(out, is)
		}
	}
	return out, s.err
}

func (s *fakeSource) CreateIssue(_ context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if s.err != nil {
		return domain.ExternalIssue{}, s.err
	}
	s.created = append(s.created, in)
	n := len(s.issues) + 1
	repo := s.ScopeName
	is := domain.ExternalIssue{Ref: fmt.Sprintf("https://github.com/%s/issues/%d", repo, n), Scope: repo, Number: n,
		Title: in.Title, Body: in.Body, Labels: in.Labels, Open: true}
	s.issues = append(s.issues, is)
	return is, nil
}

type fixture struct {
	t      *testing.T
	p      *Poller
	st     *fakeStore
	src    *fakeSource
	now    time.Time
	flag   *domain.Flag
	origin domain.Issue
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	origin := domain.Issue{ID: domain.NewID(), Key: "gc-12", Title: "A redesigned book page"}
	since := now.AddDate(0, 0, -14)
	flag := &domain.Flag{ID: domain.NewID(), Key: "new-ui", IssueID: origin.ID, State: domain.RolloutFull, AtFullSince: &since}
	f := &fixture{t: t, now: now, flag: flag, origin: origin,
		st:  &fakeStore{days: 14, flags: []*domain.Flag{flag}, issues: map[uuid.UUID]domain.Issue{origin.ID: origin}},
		src: &fakeSource{Base: trackertest.Base{ScopeName: "acme/app"}}}
	f.p = &Poller{Store: f.st, Trackers: trackertest.Resolver{Tracker: f.src}, Label: "factory", Interval: time.Hour, Now: func() time.Time { return f.now },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ListProjects: func(context.Context) ([]Project, error) {
			return []Project{{ID: uuid.New(), Repo: "acme/app"}}, nil
		}}
	return f
}

func (f *fixture) poll() {
	f.t.Helper()
	if err := f.p.Poll(f.t.Context()); err != nil {
		f.t.Fatalf("Poll: %v", err)
	}
}

// D154, D163: a flag at full for the project's days gets the issue that
// removes it, typed and labelled so intake syncs it as a task that needs no flag.
func TestOpensTheCleanupIssueOnceTheFlagIsDue(t *testing.T) {
	f := newFixture(t)
	f.poll()
	if len(f.src.created) != 1 {
		t.Fatalf("opened %d issues, want 1", len(f.src.created))
	}
	in := f.src.created[0]
	if in.Title != "Remove flag new-ui" {
		t.Errorf("title = %q", in.Title)
	}
	if want := []string{"factory", "task", "no-flag", "flag-cleanup"}; !slices.Equal(in.Labels, want) {
		t.Errorf("labels = %v, want %v", in.Labels, want)
	}
	for _, want := range []string{"`new-ui`", "gc-12", "A redesigned book page", "2026-12-06", "14 days", "Acceptance criteria", Marker(f.flag.ID)} {
		if !strings.Contains(in.Body, want) {
			t.Errorf("the body lacks %q:\n%s", want, in.Body)
		}
	}
	if f.flag.CleanupIssueRef != "https://github.com/acme/app/issues/1" {
		t.Errorf("recorded reference = %q", f.flag.CleanupIssueRef)
	}
	if err := (domain.NewExternalIssue{Title: in.Title}).Validate(); err != nil {
		t.Error(err)
	}
}

// The cleanup issue must not be taken for a flagged issue, nor be a bug.
func TestTheBodyNamesNoFlagForTheCleanupIssueItself(t *testing.T) {
	f := newFixture(t)
	f.poll()
	if got := domain.ExtractFlag(f.src.created[0].Body); got != "" {
		t.Errorf("the body names flag %q for itself", got)
	}
}

func TestWaitsUntilTheFlagIsDue(t *testing.T) {
	f := newFixture(t)
	f.now = f.now.Add(-time.Second) // 14 days minus a second
	f.poll()
	if len(f.src.created) != 0 {
		t.Fatalf("opened an issue a second early: %v", f.src.created)
	}
	f.now = f.now.Add(time.Second)
	f.poll()
	if len(f.src.created) != 1 {
		t.Fatalf("opened %d issues at the day, want 1", len(f.src.created))
	}
	// A flag not at full never gets one.
	g := newFixture(t)
	g.flag.State = domain.RolloutPercentage
	g.flag.Percentage = 25
	g.poll()
	if len(g.src.created) != 0 || g.src.listed != 0 {
		t.Errorf("a flag at 25%% opened %d issues and listed %d times", len(g.src.created), g.src.listed)
	}
}

func TestOpensOneIssuePerFlagOnRepeatedPasses(t *testing.T) {
	f := newFixture(t)
	f.poll()
	f.poll()
	f.poll()
	if len(f.src.created) != 1 {
		t.Fatalf("opened %d issues over three passes, want 1", len(f.src.created))
	}
}

// A crash between opening the issue and recording it leaves the issue on the
// provider; the next pass finds it by its marker and records it.
func TestACrashBetweenOpeningAndRecordingOpensNoSecondIssue(t *testing.T) {
	f := newFixture(t)
	f.st.failSetRef = true
	if err := f.p.Poll(t.Context()); err == nil {
		t.Fatal("a failed record went unreported")
	}
	if len(f.src.created) != 1 || f.flag.CleanupIssueRef != "" {
		t.Fatalf("after the crash: %d opened, recorded %q", len(f.src.created), f.flag.CleanupIssueRef)
	}
	f.st.failSetRef = false
	f.poll()
	if len(f.src.created) != 1 {
		t.Fatalf("the next pass opened another issue: %d in all", len(f.src.created))
	}
	if f.flag.CleanupIssueRef != f.src.issues[0].Ref {
		t.Errorf("recorded %q, want the issue opened before the crash: %q", f.flag.CleanupIssueRef, f.src.issues[0].Ref)
	}
}

// Another flag's issue is not taken for this one's.
func TestOnlyTheFlagsOwnMarkerMatches(t *testing.T) {
	f := newFixture(t)
	f.src.issues = []domain.ExternalIssue{{Ref: "https://github.com/acme/app/issues/9", Labels: []string{domain.LabelFlagCleanup},
		Body: Body(domain.Flag{Key: "other"}, f.origin, f.now) + Marker(domain.NewID())}}
	f.poll()
	if len(f.src.created) != 1 {
		t.Fatalf("opened %d issues, want 1 for this flag", len(f.src.created))
	}
}

// Once intake has synced the issue, the flag points at it.
func TestLinksTheFlagToTheSyncedIssue(t *testing.T) {
	f := newFixture(t)
	f.poll()
	if f.flag.CleanupIssueID != nil {
		t.Fatal("linked before intake synced the issue")
	}
	f.poll()
	if f.flag.CleanupIssueID != nil {
		t.Fatal("linked to an issue that does not exist yet")
	}
	synced := domain.Issue{ID: domain.NewID(), Key: "gc-30", SourceRef: f.flag.CleanupIssueRef}
	f.st.issues[synced.ID] = synced
	f.poll()
	if f.flag.CleanupIssueID == nil || *f.flag.CleanupIssueID != synced.ID {
		t.Fatalf("cleanup issue = %v, want %v", f.flag.CleanupIssueID, synced.ID)
	}
	if len(f.src.created) != 1 {
		t.Errorf("opened %d issues, want 1", len(f.src.created))
	}
}

func TestAProviderErrorIsReportedAndRetried(t *testing.T) {
	f := newFixture(t)
	f.src.err = errors.New("rate limited")
	if err := f.p.Poll(t.Context()); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("Poll = %v, want the provider's error", err)
	}
	f.src.err = nil
	f.poll()
	if len(f.src.created) != 1 {
		t.Fatalf("opened %d issues after the retry, want 1", len(f.src.created))
	}
}

func TestWithoutIntakeLabelTheLabelsStillTypeTheIssue(t *testing.T) {
	f := newFixture(t)
	f.p.Label = ""
	f.poll()
	if want := []string{"task", "no-flag", "flag-cleanup"}; !slices.Equal(f.src.created[0].Labels, want) {
		t.Errorf("labels = %v, want %v", f.src.created[0].Labels, want)
	}
}
