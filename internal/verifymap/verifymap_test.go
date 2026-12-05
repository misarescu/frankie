package verifymap

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
)

// fakeIssues is a project's issues: the ones it holds, and what the service
// asks of it.
type fakeIssues struct {
	issues    []store.IssueSummary
	listErr   error
	readyErr  error
	startErr  error
	readied   []uuid.UUID
	started   []uuid.UUID
	startedBy string
}

func (f *fakeIssues) ListProjectIssues(context.Context, uuid.UUID) ([]store.IssueSummary, error) {
	return f.issues, f.listErr
}

func (f *fakeIssues) MarkDraftsReady(_ context.Context, ids []uuid.UUID, _ string) ([]domain.Issue, error) {
	f.readied = append(f.readied, ids...)
	if f.readyErr != nil {
		return nil, f.readyErr
	}
	return []domain.Issue{{ID: ids[0], Key: "gc-9", Status: domain.IssueReady}}, nil
}

func (f *fakeIssues) RequestIssueStart(_ context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error) {
	f.started, f.startedBy = append(f.started, ids...), by
	return nil, f.startErr
}

type fakeWriter struct {
	wrote []issuewrite.Request
	err   error
}

func (f *fakeWriter) Write(_ context.Context, req issuewrite.Request) (issuewrite.Result, error) {
	f.wrote = append(f.wrote, req)
	if f.err != nil {
		return issuewrite.Result{}, f.err
	}
	return issuewrite.Result{Issue: domain.Issue{ID: uuid.New(), Key: "gc-9", Status: domain.IssueDraft}}, nil
}

func summary(key string, status domain.IssueStatus, labels ...string) store.IssueSummary {
	return store.IssueSummary{Issue: domain.Issue{ID: uuid.New(), Key: key, Status: status, Labels: labels}}
}

// M20, D251: a person's request writes one issue through the project's tracker
// with the label that picks the workflow, the no-flag label (a project with
// flags on does not refuse it), makes it ready and asks the scheduler to start
// it, as the person.
func TestOpenWritesAndStartsTheIssue_M20(t *testing.T) {
	for kind, want := range map[Kind]struct{ title, label string }{
		KindMap:      {"Write the Verify feature map", domain.LabelVerifyMap},
		KindMaintain: {"Update the Verify feature map", domain.LabelVerifyMaintain},
	} {
		t.Run(string(kind), func(t *testing.T) {
			is, wr := &fakeIssues{issues: []store.IssueSummary{summary("gc-1", domain.IssueRunning, "flag-cleanup")}}, &fakeWriter{}
			project := uuid.New()
			got, err := (&Service{Issues: is, Writer: wr}).Open(t.Context(), project, kind, "mihai")
			if err != nil || got.Key != "gc-9" {
				t.Fatalf("Open = %+v, %v", got, err)
			}
			if len(wr.wrote) != 1 {
				t.Fatalf("wrote %d issues", len(wr.wrote))
			}
			w := wr.wrote[0]
			if w.ProjectID != project || w.Type != domain.IssueTask || w.Title != want.title || w.CreatedBy != "mihai" ||
				!slices.Equal(w.Labels, []string{domain.LabelNoFlag, want.label}) {
				t.Errorf("wrote %+v", w)
			}
			if !strings.Contains(w.Body, ".factory/verify") || !strings.Contains(w.Body, "protected path") {
				t.Errorf("body = %s", w.Body)
			}
			if len(is.readied) != 1 || len(is.started) != 1 || is.started[0] != got.ID || is.startedBy != "mihai" {
				t.Errorf("readied %v, started %v by %q", is.readied, is.started, is.startedBy)
			}
		})
	}
}

// An issue of the kind that is not over blocks a second one; a merged, failed
// or canceled one does not, and the other kind does not either.
func TestOpenRefusesWhileOneIsOpen_M20(t *testing.T) {
	for status, blocks := range map[domain.IssueStatus]bool{
		domain.IssueDraft: true, domain.IssueReady: true, domain.IssueRunning: true, domain.IssueAwaitingHuman: true, domain.IssueQueued: true,
		domain.IssueMerged: false, domain.IssueReleased: false, domain.IssueFailed: false, domain.IssueCanceled: false,
	} {
		is, wr := &fakeIssues{issues: []store.IssueSummary{summary("gc-4", status, "task", domain.LabelVerifyMap)}}, &fakeWriter{}
		_, err := (&Service{Issues: is, Writer: wr}).Open(t.Context(), uuid.New(), KindMap, "mihai")
		if blocks != errors.Is(err, ErrOpen) || (blocks && !strings.Contains(err.Error(), "gc-4")) || (blocks == (len(wr.wrote) == 1)) {
			t.Errorf("status %s: err = %v, wrote %d; blocks = %v", status, err, len(wr.wrote), blocks)
		}
	}
	is := &fakeIssues{issues: []store.IssueSummary{summary("gc-4", domain.IssueRunning, domain.LabelVerifyMaintain)}}
	if _, err := (&Service{Issues: is, Writer: &fakeWriter{}}).Open(t.Context(), uuid.New(), KindMap, "mihai"); err != nil {
		t.Errorf("an open maintenance issue blocked the map: %v", err)
	}
}

// What fails after the issue is written leaves it, named, for a person to start.
func TestOpenFailures_M20(t *testing.T) {
	boom := errors.New("boom")
	wr := &fakeWriter{err: boom}
	if _, err := (&Service{Issues: &fakeIssues{}, Writer: wr}).Open(t.Context(), uuid.New(), KindMap, "mihai"); !errors.Is(err, boom) {
		t.Errorf("a refused write = %v", err)
	}
	is := &fakeIssues{startErr: boom}
	got, err := (&Service{Issues: is, Writer: &fakeWriter{}}).Open(t.Context(), uuid.New(), KindMap, "mihai")
	if !errors.Is(err, boom) || got.Key != "gc-9" {
		t.Errorf("a refused start = %+v, %v; want the written issue with the error", got, err)
	}
	is = &fakeIssues{readyErr: boom}
	if got, err = (&Service{Issues: is, Writer: &fakeWriter{}}).Open(t.Context(), uuid.New(), KindMap, "mihai"); !errors.Is(err, boom) || got.Key != "gc-9" {
		t.Errorf("a refused ready = %+v, %v", got, err)
	}
	if _, err := (&Service{Issues: &fakeIssues{listErr: boom}, Writer: &fakeWriter{}}).Open(t.Context(), uuid.New(), KindMap, "mihai"); !errors.Is(err, boom) {
		t.Errorf("an unreadable project = %v", err)
	}
}
