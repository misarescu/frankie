package issuewrite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// stopSource is a git host that stops answering on its failOn-th write.
type stopSource struct {
	fakeSource
	failOn int
}

func (s *stopSource) CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if s.failOn > 0 && s.next+1 == s.failOn {
		return domain.ExternalIssue{}, errors.New("the host is down")
	}
	return s.fakeSource.CreateIssue(ctx, repo, in)
}

var breakdown = domain.IssueBreakdown{Summary: "search in two steps", Items: []domain.PlanItem{
	// Listed out of order on purpose: t2 waits for t1, and both sit under s1.
	{ID: "t2", Type: domain.IssueTask, Title: "Search box", Body: "The box.", Parent: "s1", BlockedBy: []string{"t1"}, Flag: "search"},
	{ID: "t1", Type: domain.IssueTask, Title: "Index titles", Body: "Index.\n\nFlag: indexing", Parent: "s1", Flag: "search"},
	{ID: "s1", Type: domain.IssueStory, Title: "Search", Body: "Find books."},
	{ID: "b1", Type: domain.IssueBug, Title: "Paging", Body: "", Flag: "ignored"},
}}

// approving is an epic with the breakdown recorded and claimed by ana.
func approving(t *testing.T) (*store.Store, domain.Issue, domain.PlanProposal) {
	t.Helper()
	st, p := testStore(t)
	epic := synced(t, st, p, 1, domain.IssueEpic)
	run, err := st.CreateRun(t.Context(), store.NewRun{IssueID: epic.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "plan@1", TemporalWorkflowID: "plan-" + epic.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionRun(t.Context(), run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPlan(t.Context(), epic.ID, run.ID, breakdown); err != nil {
		t.Fatal(err)
	}
	return st, epic, claim(t, st, epic)
}

func claim(t *testing.T, st *store.Store, epic domain.Issue) domain.PlanProposal {
	t.Helper()
	_, p, err := st.ClaimPlanApproval(t.Context(), epic.ID, "ana", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// D178: the items are written parents first and blockers first, each with its
// parent and blockers as the issues just written, and the epic's plan is
// recorded as it goes.
func TestWritePlan(t *testing.T) {
	st, epic, plan := approving(t)
	src := &stopSource{}
	w := &Writer{Source: src, Store: st, Label: "factory"}

	warnings, err := w.WritePlan(t.Context(), st, "o/r", epic, plan, "ana")
	if err != nil || len(warnings) != 0 {
		t.Fatalf("WritePlan = %v, %v", warnings, err)
	}
	var titles []string
	for _, in := range src.got {
		titles = append(titles, in.Title)
	}
	// Listed t2, t1, s1, b1: written s1 (parent first), t1 (t2's blocker), t2, then b1.
	if want := "Search|Index titles|Search box|Paging"; strings.Join(titles, "|") != want {
		t.Fatalf("written in order %v, want %s", titles, want)
	}
	story, t1, t2 := src.got[0], src.got[1], src.got[2]
	if story.ParentRef != gh+"1" || t1.ParentRef != gh+"101" || t2.ParentRef != gh+"101" || len(t2.BlockedBy) != 1 || t2.BlockedBy[0] != gh+"102" {
		t.Errorf("relations: story %+v, t1 %+v, t2 %+v", story, t1, t2)
	}
	// The flag becomes a line the project reads back, unless the body names one; a bug has none.
	if !strings.HasSuffix(t2.Body, "\n\nFlag: search\n") || strings.Count(t1.Body, "Flag:") != 1 || !strings.Contains(t1.Body, "Flag: indexing") ||
		strings.Contains(src.got[3].Body, "Flag") || story.Body != "Find books." {
		t.Errorf("bodies: t2 %q, t1 %q, bug %q", t2.Body, t1.Body, src.got[3].Body)
	}
	for _, in := range src.got {
		if in.Type == "" || len(in.Labels) != 1 || in.Labels[0] != "factory" {
			t.Errorf("written without its type or intake label: %+v", in)
		}
	}

	issues, err := st.ListIssueChildren(t.Context(), epic.ID)
	if err != nil || len(issues) != 2 { // the story and the bug sit under the epic
		t.Fatalf("epic children = %v, %v", issues, err)
	}
	got, _ := st.GetIssue(t.Context(), epic.ID)
	if len(got.PlanProposal.Written) != 4 {
		t.Fatalf("recorded as written: %+v", got.PlanProposal.Written)
	}
	for _, d := range got.PlanProposal.Written {
		is, _ := st.GetIssue(t.Context(), d.IssueID)
		if is.Status != domain.IssueDraft || is.CreatedBy != "ana" {
			t.Errorf("%s = %s by %s, want a draft by ana", d.ID, is.Status, is.CreatedBy)
		}
		if d.ID == "t2" {
			if deps, _ := st.ListIssueDependencies(t.Context(), is.ID); len(deps) != 1 || deps[0].SourceRef != gh+"102" {
				t.Errorf("t2 depends on %+v", deps)
			}
		}
	}
}

// D178: an approval that stops half way continues after the issues written, so
// retrying it never writes one twice.
func TestWritePlanContinuesAfterAStop(t *testing.T) {
	st, epic, plan := approving(t)
	src := &stopSource{failOn: 3}
	w := &Writer{Source: src, Store: st}

	_, err := w.WritePlan(t.Context(), st, "o/r", epic, plan, "ana")
	if err == nil || !strings.Contains(err.Error(), "Search box") || !strings.Contains(err.Error(), "the host is down") {
		t.Fatalf("WritePlan = %v, want the stopped item and the host's reason", err)
	}
	if err := st.StopPlanApproval(t.Context(), epic.ID, err.Error()); err != nil {
		t.Fatal(err)
	}
	stopped, _ := st.GetIssue(t.Context(), epic.ID)
	if len(stopped.PlanProposal.Written) != 2 || len(src.got) != 2 {
		t.Fatalf("written %+v, host has %d", stopped.PlanProposal.Written, len(src.got))
	}

	src.failOn = 0
	retry := claim(t, st, epic)
	if _, err := w.WritePlan(t.Context(), st, "o/r", epic, retry, "bo"); err != nil {
		t.Fatal(err)
	}
	if len(src.got) != 4 {
		t.Fatalf("the host got %d issues, want 4 (no duplicates)", len(src.got))
	}
	titles := map[string]int{}
	for _, in := range src.got {
		titles[in.Title]++
	}
	for title, n := range titles {
		if n != 1 {
			t.Errorf("%q written %d times", title, n)
		}
	}
	// t2 was written by the retry, after t1 from the first try: its blocker is that issue.
	if t2 := src.got[2]; t2.Title != "Search box" || len(t2.BlockedBy) != 1 || t2.BlockedBy[0] != gh+"102" || t2.ParentRef != gh+"101" {
		t.Errorf("t2 = %+v", t2)
	}
	if err := st.FinishPlanApproval(t.Context(), epic.ID); err != nil {
		t.Fatal(err)
	}
}

// D178: a host that takes an issue and refuses its relations is reported, and
// the rest of the plan is still written.
func TestWritePlanWarnings(t *testing.T) {
	st, epic, plan := approving(t)
	src := &fakeSource{fail: errors.New("sub-issues are off")}
	warnings, err := (&Writer{Source: src, Store: st}).WritePlan(t.Context(), st, "o/r", epic, plan, "ana")
	if err != nil || len(warnings) != 4 || len(src.got) != 4 {
		t.Fatalf("warnings %v, written %d, err %v", warnings, len(src.got), err)
	}
}

// An epic Frankie made for itself has no issue on the host to hang the plan under.
func TestWritePlanNeedsASourceEpic(t *testing.T) {
	st, p := testStore(t)
	local, err := st.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueEpic, Title: "local", CreatedBy: "x"})
	if err != nil {
		t.Fatal(err)
	}
	src := &stopSource{}
	_, err = (&Writer{Source: src, Store: st}).WritePlan(t.Context(), st, "o/r", local, domain.PlanProposal{Items: breakdown.Items}, "ana")
	if !errors.Is(err, ErrNoSourceRef) || len(src.got) != 0 {
		t.Fatalf("WritePlan = %v, host got %d", err, len(src.got))
	}
}
