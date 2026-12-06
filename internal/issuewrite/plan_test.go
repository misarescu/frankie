package issuewrite

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// stopSource is a git host that stops answering on its failOn-th write.
type stopSource struct {
	fakeSource
	failOn int
}

func (s *stopSource) CreateIssue(ctx context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if s.failOn > 0 && s.next+1 == s.failOn {
		return domain.ExternalIssue{}, errors.New("the host is down")
	}
	return s.fakeSource.CreateIssue(ctx, in)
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
	if err := st.RecordPlan(t.Context(), epic.ID, run.ID, domain.PlanBreakdown, breakdown); err != nil {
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
	src := &stopSource{fakeSource: *newSource()}
	w := &Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st, Label: "factory"}

	warnings, err := w.WritePlan(t.Context(), st, epic, plan, "ana")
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
		// M21 (D273): every item carries agent-proposed, besides the intake label.
		if in.Type == "" || !slices.Contains(in.Labels, "factory") || !slices.Contains(in.Labels, domain.AgentProposedLabel) {
			t.Errorf("written without its type, intake label or agent-proposed: %+v", in)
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

var split = domain.IssueBreakdown{Summary: "lib, then api and web together", Items: []domain.PlanItem{
	// Listed out of order on purpose: api and web wait for lib.
	{ID: "api", Type: domain.IssueTask, Title: "Use the lib", Body: "Call it.", Repository: "o/api", Contract: "uses lib v2"},
	{ID: "web", Type: domain.IssueTask, Title: "Show it", Body: "Render it.", Repository: "o/web"},
	{ID: "lib", Type: domain.IssueTask, Title: "Add it", Body: "Add it.\n", Repository: "o/lib", Contract: "func Add(a, b int) int"},
}, Edges: []domain.PlanEdge{
	{From: "lib", To: "api", Mode: domain.DependencyReleased},
	{From: "api", To: "web", Mode: domain.DependencyTogether},
}}

// D198: the sub-issues of an approved split are written under the story, each
// after the ones it waits for, with its repository's line and its contract in
// its text, and each edge with its mode.
func TestWriteSplit(t *testing.T) {
	st, p := testStore(t)
	story := synced(t, st, p, 1, domain.IssueStory)
	run, err := st.CreateRun(t.Context(), store.NewRun{IssueID: story.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "plan@1", TemporalWorkflowID: "plan-" + story.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionRun(t.Context(), run.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordPlan(t.Context(), story.ID, run.ID, domain.PlanSplit, split); err != nil {
		t.Fatal(err)
	}
	plan := claim(t, st, story)
	src := &stopSource{fakeSource: *newSource()}
	w := &Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st, Label: "factory"}
	if warnings, err := w.WritePlan(t.Context(), st, story, plan, "ana"); err != nil || len(warnings) != 0 {
		t.Fatalf("WritePlan = %v, %v", warnings, err)
	}

	var titles []string
	for _, in := range src.got {
		titles = append(titles, in.Title)
	}
	if want := "Add it|Use the lib|Show it"; strings.Join(titles, "|") != want {
		t.Fatalf("written in order %v, want %s", titles, want)
	}
	lib, api, web := src.got[0], src.got[1], src.got[2]
	if want := "Add it.\n\n## Contract with the other parts\n\nfunc Add(a, b int) int\n\nRepo: o/lib\n"; lib.Body != want {
		t.Errorf("lib body = %q, want %q", lib.Body, want)
	}
	if want := "Render it.\n\nRepo: o/web\n"; web.Body != want {
		t.Errorf("web body = %q, want %q", web.Body, want)
	}
	for _, in := range src.got {
		if in.ParentRef != gh+"1" || in.Type != domain.IssueTask || len(in.Labels) < 1 {
			t.Errorf("written without the story as its parent or its type: %+v", in)
		}
	}
	if len(lib.BlockedBy) != 0 || len(api.BlockedBy) != 1 || api.BlockedBy[0] != gh+"101" || len(web.BlockedBy) != 1 || web.BlockedBy[0] != gh+"102" {
		t.Errorf("blockers: lib %v, api %v, web %v", lib.BlockedBy, api.BlockedBy, web.BlockedBy)
	}

	done, _ := st.GetIssue(t.Context(), story.ID)
	byItem := map[string]uuid.UUID{}
	for _, d := range done.PlanProposal.Written {
		byItem[d.ID] = d.IssueID
	}
	if len(byItem) != 3 {
		t.Fatalf("recorded as written: %+v", done.PlanProposal.Written)
	}
	for _, c := range []struct {
		item, on string
		mode     domain.DependencyMode
	}{{"api", "lib", domain.DependencyReleased}, {"web", "api", domain.DependencyTogether}} {
		modes, err := st.ListIssueDependencyModes(t.Context(), byItem[c.item])
		if err != nil || len(modes) != 1 || modes[byItem[c.on]] != c.mode {
			t.Errorf("%s waits for %s as %v, %v; want %s", c.item, c.on, modes, err, c.mode)
		}
	}
}

// D198: a sub-issue ships behind its story's flag, and a story that cannot be
// flagged passes that on, unless the item says otherwise.
func TestWriteSplitFlags(t *testing.T) {
	story := domain.Issue{FlagName: "new-ui"}
	it := domain.PlanItem{Body: "Do it.", Repository: "o/api"}
	if got := splitItemBody(it, story); got != "Do it.\n\nFlag: new-ui\n" {
		t.Errorf("story flag = %q", got)
	}
	it.Flag = "other"
	if got := splitItemBody(it, story); got != "Do it.\n\nFlag: other\n" {
		t.Errorf("item flag = %q", got)
	}
	noFlag := domain.Issue{Labels: []string{domain.LabelNoFlag}}
	if got := splitLabels(domain.PlanItem{}, noFlag); len(got) != 1 || got[0] != domain.LabelNoFlag {
		t.Errorf("no-flag story passes %v", got)
	}
	if got := splitLabels(domain.PlanItem{Flag: "x"}, noFlag); len(got) != 0 {
		t.Errorf("an item with a flag got %v", got)
	}
}

// D178: an approval that stops half way continues after the issues written, so
// retrying it never writes one twice.
func TestWritePlanContinuesAfterAStop(t *testing.T) {
	st, epic, plan := approving(t)
	src := &stopSource{fakeSource: *newSource(), failOn: 3}
	w := &Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}

	_, err := w.WritePlan(t.Context(), st, epic, plan, "ana")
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
	if _, err := w.WritePlan(t.Context(), st, epic, retry, "bo"); err != nil {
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
	src := newSourceFailing(errors.New("sub-issues are off"))
	warnings, err := (&Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}).WritePlan(t.Context(), st, epic, plan, "ana")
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
	src := &stopSource{fakeSource: *newSource()}
	_, err = (&Writer{Trackers: trackertest.Resolver{Tracker: src}, Store: st}).WritePlan(t.Context(), st, local, domain.PlanProposal{Items: breakdown.Items}, "ana")
	if !errors.Is(err, ErrNoSourceRef) || len(src.got) != 0 {
		t.Fatalf("WritePlan = %v, host got %d", err, len(src.got))
	}
}
