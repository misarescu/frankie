package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// commentRecorder is a tracker that remembers the comments it took.
type commentRecorder struct {
	trackertest.Base
	comments []string
	err      error
}

func (c *commentRecorder) Comment(_ context.Context, ref, body string) error {
	if c.err != nil {
		return c.err
	}
	c.comments = append(c.comments, ref+"\n"+body)
	return nil
}

// sourcedIssue is a running issue that came from a tracker issue, with a run
// and a started step.
func sourcedIssue(t *testing.T, ref string) (*Activities, IssueRunInput, StartRunResult, string) {
	t.Helper()
	st := storetest.New(t)
	p, err := st.CreateProject(t.Context(), "misarescu/Goodreads-Clone", "gc")
	if err != nil {
		t.Fatal(err)
	}
	is, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "How does search rank?",
		Status: domain.IssueReady, CreatedBy: "test", SourceRef: ref})
	if err != nil {
		t.Fatal(err)
	}
	in := IssueRunInput{IssueID: is.ID.String(), IssueKey: is.Key, Title: is.Title, Repo: "misarescu/Goodreads-Clone", BaseBranch: "main"}
	a := &Activities{Store: st, Log: quietLog()}
	run := startedRun(t, a, in)
	step := startStep(t, a, StepStart{RunID: run.RunID, StepID: "report", Kind: domain.StepAction, Attempt: 1})
	return a, in, run, step
}

// M21 (D271): issue.comment posts the report on the tracker issue, naming the
// run, and a retry of the same step posts nothing more.
func TestCommentOnIssue(t *testing.T) {
	const ref = "https://github.com/misarescu/Goodreads-Clone/issues/12"
	a, in, run, step := sourcedIssue(t, ref)
	tr := &commentRecorder{}
	a.Trackers = trackertest.Resolver{Tracker: tr}
	req := CommentRequest{RunID: run.RunID, StepRunID: step, Body: "**Summary**\n\nIt sorts by rating.\n"}
	for range 2 {
		if _, err := activityEnv(a).ExecuteActivity(a.CommentOnIssue, in, req); err != nil {
			t.Fatal(err)
		}
	}
	if len(tr.comments) != 1 {
		t.Fatalf("comments = %q, want one", tr.comments)
	}
	c := tr.comments[0]
	if !strings.HasPrefix(c, ref+"\n**Summary**") || !strings.Contains(c, "Posted by Frankie from run "+run.RunID+" of "+in.IssueKey) {
		t.Errorf("comment = %q", c)
	}
	events, _ := a.Store.ListRunEvents(t.Context(), uuid.MustParse(run.RunID), 0, 100)
	posted := 0
	for _, e := range events {
		if e.Type == domain.EventIssueComment && payloadPosted(e.Payload) == "true" {
			posted++
		}
	}
	if posted != 1 {
		t.Errorf("issue_comment events = %d, want 1", posted)
	}
}

// A failed post is an error the workflow retries, and leaves no event behind
// that would make the retry skip it.
func TestCommentOnIssueRetriesAFailedPost(t *testing.T) {
	a, in, run, step := sourcedIssue(t, "https://github.com/misarescu/Goodreads-Clone/issues/12")
	tr := &commentRecorder{err: errors.New("403 resource not accessible")}
	a.Trackers = trackertest.Resolver{Tracker: tr}
	req := CommentRequest{RunID: run.RunID, StepRunID: step, Body: "report"}
	if _, err := activityEnv(a).ExecuteActivity(a.CommentOnIssue, in, req); err == nil {
		t.Fatal("a refused comment succeeded")
	}
	tr.err = nil
	if _, err := activityEnv(a).ExecuteActivity(a.CommentOnIssue, in, req); err != nil || len(tr.comments) != 1 {
		t.Fatalf("retry: %v, comments %q", err, tr.comments)
	}
}

// A native issue has no tracker issue: the step succeeds and the report stays
// on the run.
func TestCommentOnIssueWithoutATrackerIssue(t *testing.T) {
	a, in, run, step := sourcedIssue(t, "")
	tr := &commentRecorder{}
	a.Trackers = trackertest.Resolver{Tracker: tr}
	if _, err := activityEnv(a).ExecuteActivity(a.CommentOnIssue, in, CommentRequest{RunID: run.RunID, StepRunID: step, Body: "report"}); err != nil {
		t.Fatal(err)
	}
	if len(tr.comments) != 0 {
		t.Errorf("comments = %q, want none", tr.comments)
	}
	events, _ := a.Store.ListRunEvents(t.Context(), uuid.MustParse(run.RunID), 0, 100)
	for _, e := range events {
		if e.Type == domain.EventIssueComment && payloadPosted(e.Payload) == "false" {
			return
		}
	}
	t.Error("no issue_comment event says nothing was posted")
}

// A comment over the tracker's limit is cut, on a character boundary, and says so.
func TestCommentOnIssueCutsALongReport(t *testing.T) {
	a, in, run, step := sourcedIssue(t, "https://github.com/misarescu/Goodreads-Clone/issues/12")
	tr := &commentRecorder{}
	a.Trackers = trackertest.Resolver{Tracker: tr}
	body := strings.Repeat("é", maxIssueComment)
	if _, err := activityEnv(a).ExecuteActivity(a.CommentOnIssue, in, CommentRequest{RunID: run.RunID, StepRunID: step, Body: body}); err != nil {
		t.Fatal(err)
	}
	if len(tr.comments) != 1 || len(tr.comments[0]) > maxIssueComment+300 || !strings.Contains(tr.comments[0], "The report is cut here") {
		t.Fatalf("comment of %d bytes: %.80q", len(fmt.Sprint(tr.comments)), tr.comments)
	}
}

// payloadPosted reads the posted flag of an issue_comment payload; Postgres
// stores the payload as jsonb, which spaces its JSON, so it is decoded.
func payloadPosted(payload []byte) string {
	var p struct {
		Posted *bool `json:"posted"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Posted == nil {
		return ""
	}
	return strconv.FormatBool(*p.Posted)
}
