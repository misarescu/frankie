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
	// proofs feeds a maintenance issue (frk-30); byKey answers GetIssue and
	// marked records what MarkVerifyChangesMapped was given.
	proofs   []store.VerifyRunChange
	byKey    map[uuid.UUID]domain.Issue
	proofErr error
	marked   []uuid.UUID
	markedIn string
}

func (f *fakeIssues) ListProjectIssues(context.Context, uuid.UUID) ([]store.IssueSummary, error) {
	return f.issues, f.listErr
}

func (f *fakeIssues) GetIssue(_ context.Context, id uuid.UUID) (domain.Issue, error) {
	if is, ok := f.byKey[id]; ok {
		return is, nil
	}
	return domain.Issue{}, store.ErrNotFound
}

func (f *fakeIssues) ListUnmappedVerifiedChanges(context.Context, uuid.UUID) ([]store.VerifyRunChange, error) {
	return f.proofs, f.proofErr
}

func (f *fakeIssues) MarkVerifyChangesMapped(_ context.Context, ids []uuid.UUID, issueKey string) (int64, error) {
	f.marked = append(f.marked, ids...)
	f.markedIn = issueKey
	return int64(len(ids)), nil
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

// frk-30, D286: a maintenance issue lists the verified changes a Verify run
// proved, with the steps the verifier walked and a link to the evidence, and
// marks them read with its own key so the next update does not repeat them. A
// map issue neither lists nor marks them.
func TestOpenMaintainFeedsProvenChanges_frk30(t *testing.T) {
	changeID, issueID, evidence := uuid.New(), uuid.New(), uuid.New()
	is := &fakeIssues{
		proofs: []store.VerifyRunChange{{
			ID: changeID, IssueID: issueID, Status: domain.ChangeVerified,
			Steps: []string{"open the board", "move a card"}, EvidenceIDs: []uuid.UUID{evidence},
		}},
		byKey: map[uuid.UUID]domain.Issue{issueID: {ID: issueID, Key: "gc-7", Title: "Move a card by drag"}},
	}
	wr := &fakeWriter{}
	svc := &Service{Issues: is, Writer: wr, PublicURL: "https://frankie.example.org"}
	if _, err := svc.Open(t.Context(), uuid.New(), KindMaintain, "frankie"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	body := wr.wrote[0].Body
	for _, want := range []string{
		"## Proven changes to add",
		"### gc-7: Move a card by drag",
		"1. open the board",
		"2. move a card",
		"https://frankie.example.org/api/verify/evidence/" + evidence.String(),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("maintain body missing %q:\n%s", want, body)
		}
	}
	if len(is.marked) != 1 || is.marked[0] != changeID || is.markedIn != "gc-9" {
		t.Errorf("marked %v in %q, want [%s] in gc-9", is.marked, is.markedIn, changeID)
	}

	is = &fakeIssues{
		proofs: []store.VerifyRunChange{{ID: changeID, IssueID: issueID, Status: domain.ChangeVerified, Steps: []string{"open the board"}}},
		byKey:  map[uuid.UUID]domain.Issue{issueID: {ID: issueID, Key: "gc-7", Title: "Move a card"}},
	}
	wr = &fakeWriter{}
	if _, err := (&Service{Issues: is, Writer: wr}).Open(t.Context(), uuid.New(), KindMap, "mihai"); err != nil {
		t.Fatalf("Open map: %v", err)
	}
	if strings.Contains(wr.wrote[0].Body, "Proven changes to add") || len(is.marked) != 0 {
		t.Errorf("a map issue carried proofs or marked them: body=%s marked=%v", wr.wrote[0].Body, is.marked)
	}
}

// frk-30: a proof whose issue no longer exists is left out of the body but is
// still marked read, so it does not repeat.
func TestOpenMaintainMarksAProofWithoutAnIssue_frk30(t *testing.T) {
	id := uuid.New()
	is := &fakeIssues{proofs: []store.VerifyRunChange{{ID: id, IssueID: uuid.New()}}}
	wr := &fakeWriter{}
	if _, err := (&Service{Issues: is, Writer: wr}).Open(t.Context(), uuid.New(), KindMaintain, "frankie"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if strings.Contains(wr.wrote[0].Body, "Proven changes") || len(is.marked) != 1 || is.marked[0] != id {
		t.Errorf("body=%s marked=%v", wr.wrote[0].Body, is.marked)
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
