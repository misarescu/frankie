package store

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestUpsertChangeRequestIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	is := mustIssue(t, s, mustProject(t, s).ID, "running")
	r1 := mustRun(t, s, is.ID)
	in := NewChangeRequest{IssueID: is.ID, RunID: r1.ID, Repo: "misarescu/toy", Number: 7,
		ProviderRef: "https://github.com/misarescu/toy/pull/7", Branch: "agent/p-1/x", HeadSHA: "aaa"}
	first, err := s.UpsertChangeRequest(t.Context(), in)
	if err != nil {
		t.Fatalf("UpsertChangeRequest: %v", err)
	}
	in.HeadSHA = "bbb"
	second, err := s.UpsertChangeRequest(t.Context(), in)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if second.ID != first.ID || second.HeadSHA != "bbb" || second.Status != "open" {
		t.Errorf("second = %+v; want the same row with the new head", second)
	}
	list, err := s.ListChangeRequestsForIssue(t.Context(), is.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if _, err := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is.ID, RunID: r1.ID}); err == nil {
		t.Error("incomplete change request accepted")
	}
}

// mustChangeRequest opens change request number for an issue in status.
func mustChangeRequest(t *testing.T, s *Store, status domain.IssueStatus, number int) (domain.Issue, domain.Run, domain.ChangeRequest) {
	t.Helper()
	is := mustIssue(t, s, mustProject(t, s).ID, status)
	r := mustRun(t, s, is.ID)
	cr, err := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is.ID, RunID: r.ID, Repo: "misarescu/toy", Number: number,
		ProviderRef: "https://github.com/misarescu/toy/pull/1", Branch: "agent/p-1/x", HeadSHA: "aaa"})
	if err != nil {
		t.Fatal(err)
	}
	return is, r, cr
}

// D61: only open change requests of issues waiting for a person are watched.
func TestListChangeRequestsAwaitingMerge(t *testing.T) {
	s := newTestStore(t)
	_, waitingRun, waiting := mustChangeRequest(t, s, domain.IssueAwaitingHuman, 1)
	// The run that opened it has ended, leaving the issue to a person.
	for _, to := range []domain.ExecStatus{domain.ExecRunning, domain.ExecSucceeded} {
		from := map[domain.ExecStatus]domain.ExecStatus{domain.ExecRunning: domain.ExecPending, domain.ExecSucceeded: domain.ExecRunning}[to]
		if _, err := s.TransitionRun(t.Context(), waitingRun.ID, from, to); err != nil {
			t.Fatal(err)
		}
	}
	mustChangeRequest(t, s, domain.IssueRunning, 2)
	_, _, closed := mustChangeRequest(t, s, domain.IssueAwaitingHuman, 3)
	// D91: an issue waiting inside a run that is still going is not watched.
	_, busyRun, _ := mustChangeRequest(t, s, domain.IssueAwaitingHuman, 4)
	if _, err := s.TransitionRun(t.Context(), busyRun.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordChangeRequestClosed(t.Context(), closed.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListChangeRequestsAwaitingMerge(t.Context())
	if err != nil || len(got) != 1 || got[0].ID != waiting.ID {
		t.Fatalf("awaiting merge = %+v, %v; want only %v", got, err, waiting.ID)
	}
}

func TestRecordChangeRequestMerged(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	is, run, cr := mustChangeRequest(t, s, domain.IssueAwaitingHuman, 1)

	got, err := s.RecordChangeRequestMerged(ctx, cr.ID, "m1")
	if err != nil || got.Status != domain.IssueMerged {
		t.Fatalf("RecordChangeRequestMerged = %s, %v; want merged", got.Status, err)
	}
	crs, _ := s.ListChangeRequestsForIssue(ctx, is.ID)
	if len(crs) != 1 || crs[0].Status != string(domain.ChangeRequestMerged) {
		t.Fatalf("change request = %+v, want merged", crs)
	}
	// M7, D110: the merge's commit and time are recorded.
	if crs[0].MergeSHA != "m1" || crs[0].MergedAt == nil {
		t.Errorf("merge = %q at %v, want m1 at a time", crs[0].MergeSHA, crs[0].MergedAt)
	}
	// The run's transcript shows the merge.
	events, err := s.ListRunEvents(ctx, run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var change domain.StateChange
	for _, e := range events {
		if e.Type == domain.EventStateChange {
			_ = json.Unmarshal(e.Payload, &change)
		}
	}
	if change.Entity != "change_request" || change.To != "merged" {
		t.Errorf("last run state change = %+v, want the change request merged", change)
	}

	again, err := s.RecordChangeRequestMerged(ctx, cr.ID, "m1")
	if err != nil || again.Status != domain.IssueMerged {
		t.Fatalf("second record = %s, %v; want a no-op", again.Status, err)
	}
	if err := s.RecordChangeRequestClosed(ctx, cr.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("closing a merged change request = %v, want ErrConflict", err)
	}
}

// M7 (D121): the merge queue's merge moves its queued issue to merged with
// the change request, so the release the merge asks for contains it.
func TestRecordChangeRequestMergedFromTheQueue(t *testing.T) {
	s := newTestStore(t)
	_, _, cr := mustChangeRequest(t, s, domain.IssueQueued, 1)
	got, err := s.RecordChangeRequestMerged(t.Context(), cr.ID, "m1")
	if err != nil || got.Status != domain.IssueMerged {
		t.Fatalf("RecordChangeRequestMerged = %s, %v; want merged", got.Status, err)
	}
}

// An issue that moved on keeps its status; the change request is still merged.
func TestRecordChangeRequestMergedLeavesBusyIssue(t *testing.T) {
	s := newTestStore(t)
	is, _, cr := mustChangeRequest(t, s, domain.IssueRunning, 1)
	got, err := s.RecordChangeRequestMerged(t.Context(), cr.ID, "")
	if err != nil || got.ID != is.ID || got.Status != domain.IssueRunning {
		t.Fatalf("RecordChangeRequestMerged = %s, %v; want the issue still running", got.Status, err)
	}
	crs, _ := s.ListChangeRequestsForIssue(t.Context(), is.ID)
	if crs[0].Status != string(domain.ChangeRequestMerged) {
		t.Errorf("change request status = %s, want merged", crs[0].Status)
	}
}

func TestRecordChangeRequestClosed(t *testing.T) {
	s := newTestStore(t)
	is, _, cr := mustChangeRequest(t, s, domain.IssueAwaitingHuman, 1)
	for range 2 { // the repeat is a no-op
		if err := s.RecordChangeRequestClosed(t.Context(), cr.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.GetIssue(t.Context(), is.ID)
	if got.Status != domain.IssueAwaitingHuman {
		t.Errorf("issue = %s, want awaiting_human kept (open question 11)", got.Status)
	}
}

// M15 (D175): an issue across repositories has a change request in each, and is
// merged only when the last of them is; a closed one holds it back.
func TestRecordChangeRequestMergedWaitsForTheRunsOtherChangeRequests(t *testing.T) {
	s := newTestStore(t)
	project := mustProject(t, s)
	is := mustIssue(t, s, project.ID, domain.IssueQueued)
	r := mustRun(t, s, is.ID)
	open := func(repo string, number int) domain.ChangeRequest {
		cr, err := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is.ID, RunID: r.ID, Repo: repo, Number: number,
			ProviderRef: "https://github.com/" + repo + "/pull/1", Branch: "agent/p-1/x", HeadSHA: "aaa"})
		if err != nil {
			t.Fatal(err)
		}
		return cr
	}
	web, mobile := open("misarescu/toy", 7), open("misarescu/toy-mobile", 7)
	// The board shows the latest change request and how many the run opened.
	if issues, err := s.ListProjectIssues(t.Context(), project.ID); err != nil || len(issues) != 1 || issues[0].LatestChangeRequest.RunCount != 2 {
		t.Fatalf("board = %+v, %v; want the run's two change requests counted", issues, err)
	}

	got, err := s.RecordChangeRequestMerged(t.Context(), web.ID, "m1")
	if err != nil || got.Status != domain.IssueQueued {
		t.Fatalf("after the first merge: %v, %v; the issue waits for the other change request", got.Status, err)
	}
	got, err = s.RecordChangeRequestMerged(t.Context(), mobile.ID, "m2")
	if err != nil || got.Status != domain.IssueMerged {
		t.Fatalf("after the last merge: %v, %v; want merged", got.Status, err)
	}

	// A closed change request holds the issue back: its change never merged,
	// and the run fails when it cannot be enqueued, which needs the issue not
	// merged yet.
	is2 := mustIssue(t, s, mustProject(t, s).ID, domain.IssueQueued)
	r2 := mustRun(t, s, is2.ID)
	one, _ := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is2.ID, RunID: r2.ID, Repo: "misarescu/a", Number: 1, ProviderRef: "u", Branch: "b", HeadSHA: "h"})
	two, _ := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is2.ID, RunID: r2.ID, Repo: "misarescu/b", Number: 1, ProviderRef: "u", Branch: "b", HeadSHA: "h"})
	if err := s.RecordChangeRequestClosed(t.Context(), two.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RecordChangeRequestMerged(t.Context(), one.ID, "m"); err != nil || got.Status != domain.IssueQueued {
		t.Errorf("with the other closed: %v, %v; want the issue still queued", got.Status, err)
	}

	// A repository whose closed change request was replaced by a merged one does not hold it back.
	three, _ := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is2.ID, RunID: r2.ID, Repo: "misarescu/b", Number: 2, ProviderRef: "u", Branch: "b", HeadSHA: "h2"})
	if got, err := s.RecordChangeRequestMerged(t.Context(), three.ID, "m2"); err != nil || got.Status != domain.IssueMerged {
		t.Errorf("with the closed one replaced and merged: %v, %v; want merged", got.Status, err)
	}
}
