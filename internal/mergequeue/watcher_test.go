package mergequeue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// fakeSource answers by change request number; unknown numbers fail.
type fakeSource struct {
	status map[int]domain.ChangeRequestStatus
	asked  []int
}

func (f *fakeSource) ChangeRequestStatus(_ context.Context, _ string, n int) (domain.ChangeRequestStatus, error) {
	f.asked = append(f.asked, n)
	if st, ok := f.status[n]; ok {
		return st, nil
	}
	return "", errors.New("502 bad gateway")
}

func openCR(t *testing.T, s *store.Store, p domain.Project, status domain.IssueStatus, number int) (domain.Issue, domain.ChangeRequest) {
	t.Helper()
	is, err := s.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "t", Status: status, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.CreateRun(t.Context(), store.NewRun{IssueID: is.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "1",
		TemporalWorkflowID: fmt.Sprintf("issue-%s", is.Key)})
	if err != nil {
		t.Fatal(err)
	}
	// The run that opened the change request has ended (D91: a run still
	// going handles merges itself).
	if _, err := s.TransitionRun(t.Context(), run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionRun(t.Context(), run.ID, domain.ExecRunning, domain.ExecSucceeded); err != nil {
		t.Fatal(err)
	}
	cr, err := s.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: is.ID, RunID: run.ID, Repo: "o/r", Number: number,
		ProviderRef: fmt.Sprintf("https://github.com/o/r/pull/%d", number), Branch: "agent/" + is.Key + "/x", HeadSHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	return is, cr
}

// D61: a change request a person merged moves its issue to merged; one closed
// without merging is recorded and the issue waits on; an open one stays watched.
func TestWatcherPoll(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "o/r", "or")
	if err != nil {
		t.Fatal(err)
	}
	merged, _ := openCR(t, s, p, domain.IssueAwaitingHuman, 1)
	closed, _ := openCR(t, s, p, domain.IssueAwaitingHuman, 2)
	open, _ := openCR(t, s, p, domain.IssueAwaitingHuman, 3)
	openCR(t, s, p, domain.IssueRunning, 4) // its run is still going: not watched
	src := &fakeSource{status: map[int]domain.ChangeRequestStatus{
		1: domain.ChangeRequestMerged, 2: domain.ChangeRequestClosed, 3: domain.ChangeRequestOpen, 4: domain.ChangeRequestMerged}}
	w := &Watcher{Store: s, Source: src, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	if err := w.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		is   domain.Issue
		want domain.IssueStatus
	}{{merged, domain.IssueMerged}, {closed, domain.IssueAwaitingHuman}, {open, domain.IssueAwaitingHuman}} {
		got, err := s.GetIssue(ctx, tt.is.ID)
		if err != nil || got.Status != tt.want {
			t.Errorf("%s = %s, %v; want %s", tt.is.Key, got.Status, err, tt.want)
		}
	}
	if strings.Contains(fmt.Sprint(src.asked), "4") {
		t.Errorf("asked about %v; the running issue's change request is not watched", src.asked)
	}

	// Only the still-open change request is asked about again.
	src.asked = nil
	if err := w.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(src.asked) != "[3]" {
		t.Errorf("second poll asked about %v, want [3]", src.asked)
	}
}

// D199: a change request a person merged is reported once it is recorded, so
// the control plane can ask for the release a dependent waits for; the hook's
// failure is not the poll's.
func TestWatcherPollTellsOfAHandMerge(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	merged, cr := openCR(t, s, p, domain.IssueAwaitingHuman, 1)
	openCR(t, s, p, domain.IssueAwaitingHuman, 2)
	var told []string
	w := &Watcher{Store: s, Source: &fakeSource{status: map[int]domain.ChangeRequestStatus{1: domain.ChangeRequestMerged, 2: domain.ChangeRequestOpen}},
		OnMerged: func(_ context.Context, got domain.ChangeRequest, is domain.Issue) error {
			told = append(told, fmt.Sprintf("%s %d %s", is.Key, got.Number, is.Status))
			return errors.New("the provider is down")
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for range 2 {
		if err := w.Poll(t.Context()); err != nil {
			t.Fatalf("Poll = %v, want the hook's failure only logged", err)
		}
	}
	if want := fmt.Sprintf("%s 1 merged", merged.Key); len(told) != 1 || told[0] != want || cr.Number != 1 {
		t.Fatalf("told = %v, want once: %q", told, want)
	}
}

// A provider error for one change request does not stop the others.
func TestWatcherPollReportsErrors(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	openCR(t, s, p, domain.IssueAwaitingHuman, 9) // unknown to the source: fails
	merged, _ := openCR(t, s, p, domain.IssueAwaitingHuman, 1)
	w := &Watcher{Store: s, Source: &fakeSource{status: map[int]domain.ChangeRequestStatus{1: domain.ChangeRequestMerged}},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := w.Poll(t.Context()); err == nil || !strings.Contains(err.Error(), "o/r#9") {
		t.Fatalf("err = %v, want the failing change request named", err)
	}
	if got, _ := s.GetIssue(t.Context(), merged.ID); got.Status != domain.IssueMerged {
		t.Errorf("%s = %s, want merged despite the other error", merged.Key, got.Status)
	}
}

// lockedSource is a ChangeRequestSource a test can change while Run polls.
type lockedSource struct {
	mu     sync.Mutex
	status domain.ChangeRequestStatus
}

func (l *lockedSource) set(st domain.ChangeRequestStatus) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.status = st
}

func (l *lockedSource) ChangeRequestStatus(context.Context, string, int) (domain.ChangeRequestStatus, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status, nil
}

func issueStatusIs(s *store.Store, id uuid.UUID, want domain.IssueStatus) bool {
	got, err := s.GetIssue(context.Background(), id)
	return err == nil && got.Status == want
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// D152, D155: a hint that a change request changed polls the watcher at once.
func TestWatcherRunPollsOnAHint(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	is, _ := openCR(t, s, p, domain.IssueAwaitingHuman, 1)
	src := &lockedSource{status: domain.ChangeRequestOpen}
	bus := hints.NewBus()
	w := &Watcher{Store: s, Source: src, Interval: time.Hour, Hints: bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go w.Run(ctx)
	time.Sleep(100 * time.Millisecond) // the first poll sees it open

	src.set(domain.ChangeRequestMerged)
	bus.Publish(domain.ProviderHint{Repo: "o/r", Kind: domain.HintCI, SHA: "abc"}) // not a change request hint
	time.Sleep(100 * time.Millisecond)
	if issueStatusIs(s, is.ID, domain.IssueMerged) {
		t.Fatal("a CI hint polled the change requests")
	}
	bus.Publish(domain.ProviderHint{Repo: "o/r", Kind: domain.HintChangeRequest, Number: 1})
	eventually(t, "the hinted poll", func() bool { return issueStatusIs(s, is.ID, domain.IssueMerged) })
}

// D152: polling still works with no hints.
func TestWatcherRunPollsWithoutHints(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	is, _ := openCR(t, s, p, domain.IssueAwaitingHuman, 1)
	src := &lockedSource{status: domain.ChangeRequestOpen}
	w := &Watcher{Store: s, Source: src, Interval: 50 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go w.Run(ctx)
	time.Sleep(100 * time.Millisecond)
	src.set(domain.ChangeRequestMerged)
	eventually(t, "the next poll", func() bool { return issueStatusIs(s, is.ID, domain.IssueMerged) })
}
