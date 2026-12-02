package activities

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// jointFixture is two sub-issues of one story in two repositories, each with its
// run, change request and enqueue step, as their runs reach the merge queue
// step: the API's is the queue fixture's, the mobile client's is added (D199).
type jointFixture struct {
	*queueFixture
	q       *fakeStarter
	story   domain.Issue
	mobile  IssueRunInput
	mobRun  StartRunResult
	mobCR   domain.ChangeRequest
	members []string
}

func newJointFixture(t *testing.T) *jointFixture {
	t.Helper()
	f := newQueueActivityFixture(t)
	q := &fakeStarter{}
	f.a.Queue, f.a.TaskQueue = q, "frankie"
	ctx := t.Context()
	projectID := issueProjectID(t, f.a, f.in)
	story, err := f.a.Store.CreateIssue(ctx, store.NewIssue{ProjectID: projectID, Type: domain.IssueStory, Title: "story", Status: domain.IssueDraft, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	mob, err := f.a.Store.CreateIssue(ctx, store.NewIssue{ProjectID: projectID, ParentID: &story.ID, Type: domain.IssueTask, Title: "Move the client",
		Status: domain.IssueReady, CreatedBy: "t"})
	if err != nil {
		t.Fatal(err)
	}
	mobIn := IssueRunInput{IssueID: mob.ID.String(), IssueKey: mob.Key, Title: mob.Title, Repo: mobileRepo, BaseBranch: "develop"}
	// The activity environment gives every execution one Temporal run ID, so the
	// second issue's run is made here.
	mobRun, err := f.a.Store.CreateRun(ctx, store.NewRun{IssueID: mob.ID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "v1",
		TemporalWorkflowID: "issue-" + mob.Key, TemporalRunID: "temporal-" + mob.Key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionRun(ctx, mobRun.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionIssue(ctx, mob.ID, domain.IssueReady, domain.IssueRunning); err != nil {
		t.Fatal(err)
	}
	run := StartRunResult{RunID: mobRun.ID.String(), Branch: BranchName(mob.Key, mob.Title)}
	cr, err := f.a.Store.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: mob.ID, RunID: uuid.MustParse(run.RunID), Repo: mobileRepo, Number: 4,
		ProviderRef: "https://github.com/" + mobileRepo + "/pull/4", Branch: run.Branch, HeadSHA: queuedBase})
	if err != nil {
		t.Fatal(err)
	}
	return &jointFixture{queueFixture: f, q: q, story: story, mobile: mobIn, mobRun: run, mobCR: cr,
		members: []string{f.in.IssueID, mob.ID.String()}}
}

// part is the request the API's run (api true) or the mobile client's makes at
// its enqueue step.
func (f *jointFixture) part(t *testing.T, api bool) JointPartRequest {
	t.Helper()
	joint := &JointInput{StoryID: f.story.ID.String(), Members: f.members}
	if api {
		in := f.in
		in.Joint = joint
		joint.Position = 1
		stepID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "enqueue", Kind: domain.StepAction, Attempt: 1})
		return JointPartRequest{Issue: in, RunID: f.run.RunID, StepRunID: stepID, WorkflowID: "issue-gc-1", StepID: "enqueue", Attempt: 1,
			Branch: f.run.Branch, HeadSHA: queuedHead, Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run test"}}}, Method: domain.MergeSquash}
	}
	in := f.mobile
	in.Joint = joint
	joint.Position = 2
	stepID := startStep(t, f.a, StepStart{RunID: f.mobRun.RunID, StepID: "enqueue", Kind: domain.StepAction, Attempt: 1})
	return JointPartRequest{Issue: in, RunID: f.mobRun.RunID, StepRunID: stepID, WorkflowID: "issue-" + f.mobile.IssueKey, StepID: "enqueue", Attempt: 1,
		Branch: f.mobRun.Branch, HeadSHA: queuedBase, Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run test"}}}, Method: domain.MergeSquash}
}

func (f *jointFixture) submit(t *testing.T, req JointPartRequest) error {
	t.Helper()
	_, err := activityEnv(f.a).ExecuteActivity(f.a.SubmitJointPart, req)
	return err
}

// D199: an issue's run hands its part of the change set to the project's
// coordinator and waits queued; nothing enters a merge queue yet, and the part
// names the group.
func TestSubmitJointPart(t *testing.T) {
	f := newJointFixture(t)
	req := f.part(t, true)
	for range 2 { // a retry signals again, and changes nothing else
		if err := f.submit(t, req); err != nil {
			t.Fatal(err)
		}
	}
	issue, _ := f.a.Store.GetIssue(t.Context(), uuid.MustParse(f.in.IssueID))
	if issue.Status != domain.IssueQueued {
		t.Errorf("issue %s, want queued", issue.Status)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(req.StepRunID))
	if step.Status != domain.ExecRunning || step.CommitSHA != queuedHead {
		t.Errorf("step = %s at %q", step.Status, step.CommitSHA)
	}
	if len(f.q.calls) != 2 {
		t.Fatalf("calls = %+v", f.q.calls)
	}
	c := f.q.calls[0]
	if c.id != "change-sets/gc" || c.signal != ChangeSetSubmitSignal || c.opts.ID != c.id || c.workflow != "ChangeSets" || c.input.(ChangeSetsInput).Project != "gc" {
		t.Fatalf("call = %+v", c)
	}
	part := c.arg.(ChangeSetSubmission)
	if part.SetID != "" || part.IssueID != f.in.IssueID || part.RunID != f.run.RunID || part.WorkflowID != "issue-gc-1" || part.StepID != "enqueue" || part.Attempt != 1 ||
		part.Joint == nil || part.Joint.StoryID != f.story.ID.String() || !slices.Equal(part.Joint.Members, f.members) || part.Joint.Position != 1 || len(part.Members) != 1 {
		t.Fatalf("part = %+v", part)
	}
	m := part.Members[0]
	if m.Repo != f.in.Repo || m.Entry.ChangeRequestID != f.cr.ID.String() || m.Entry.Number != f.cr.Number || m.Entry.RunID != f.run.RunID ||
		m.Entry.WorkflowID != "issue-gc-1" || m.Entry.StepID != "enqueue" || len(m.Entry.Gates) != 1 || m.Entry.Method != domain.MergeSquash {
		t.Errorf("member = %+v", m)
	}
	if set, err := f.a.Store.GetChangeSet(t.Context(), ChangeSetID(f.run.RunID, "enqueue", 1)); err == nil {
		t.Errorf("a set %+v exists before the group is complete", set)
	}
}

func TestSubmitJointPartFails(t *testing.T) {
	t.Run("a partner was canceled", func(t *testing.T) {
		f := newJointFixture(t)
		if _, err := f.a.Store.TransitionIssue(t.Context(), uuid.MustParse(f.mobile.IssueID), domain.IssueRunning, domain.IssueCanceled); err != nil {
			t.Fatal(err)
		}
		if err := f.submit(t, f.part(t, true)); err == nil || len(f.q.calls) != 0 {
			t.Fatalf("submitted with a canceled partner: %v, %d calls", err, len(f.q.calls))
		}
	})
	t.Run("a partner that failed is waited for", func(t *testing.T) {
		f := newJointFixture(t)
		if _, err := f.a.Store.TransitionIssue(t.Context(), uuid.MustParse(f.mobile.IssueID), domain.IssueRunning, domain.IssueFailed); err != nil {
			t.Fatal(err)
		}
		if err := f.submit(t, f.part(t, true)); err != nil || len(f.q.calls) != 1 {
			t.Fatalf("a failed partner can be retried: %v, %d calls", err, len(f.q.calls))
		}
	})
	t.Run("not a member", func(t *testing.T) {
		f := newJointFixture(t)
		req := f.part(t, true)
		req.Issue.Joint.Members = []string{f.mobile.IssueID, uuid.NewString()}
		if err := f.submit(t, req); err == nil || len(f.q.calls) != 0 {
			t.Fatalf("submitted by a non-member: %v", err)
		}
	})
	t.Run("no change request", func(t *testing.T) {
		f := newJointFixture(t)
		if err := f.a.Store.RecordChangeRequestClosed(t.Context(), f.cr.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.submit(t, f.part(t, true)); err == nil || len(f.q.calls) != 0 {
			t.Fatalf("submitted without an open change request: %v", err)
		}
	})
	t.Run("no queue configured", func(t *testing.T) {
		f := newJointFixture(t)
		f.a.Queue = nil
		if err := f.submit(t, f.part(t, true)); err == nil {
			t.Fatal("submitted without a queue")
		}
	})
}

// formed is the set the coordinator forms of the two parts: the API's first.
func (f *jointFixture) formed(t *testing.T) ChangeSetSubmission {
	t.Helper()
	for _, api := range []bool{true, false} {
		if err := f.submit(t, f.part(t, api)); err != nil {
			t.Fatal(err)
		}
	}
	parts := []ChangeSetSubmission{f.q.calls[0].arg.(ChangeSetSubmission), f.q.calls[1].arg.(ChangeSetSubmission)}
	f.q.calls = nil
	first := parts[0]
	sub := ChangeSetSubmission{Coordinator: first.Coordinator, IssueID: first.IssueID, IssueKey: first.IssueKey, RunID: first.RunID, WorkflowID: first.WorkflowID,
		StepID: first.StepID, Attempt: first.Attempt, Joint: &JointSubmission{StoryID: first.Joint.StoryID, Members: first.Joint.Members}}
	for _, p := range parts {
		sub.Members = append(sub.Members, p.Members...)
	}
	sub.SetID = JointSetID(sub.Joint.StoryID, sub.Participants()).String()
	for i := range sub.Members {
		e := &sub.Members[i].Entry
		e.SetID, e.Hold, e.ReportTo = sub.SetID, true, sub.Coordinator
	}
	return sub
}

// D179, D199: admitting the set the coordinator formed records it as the
// story's, makes both change requests its members, and puts each on its own
// repository's queue.
func TestAdmitJointChangeSet(t *testing.T) {
	f := newJointFixture(t)
	sub := f.formed(t)
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatalf("AdmitChangeSet: %v", err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	if !out.Admitted {
		t.Fatalf("admit = %+v", out)
	}
	set, err := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(sub.SetID))
	if err != nil || set.Status != domain.ChangeSetAdmitted || set.StoryID == nil || *set.StoryID != f.story.ID ||
		set.IssueID.String() != f.in.IssueID || set.RunID.String() != f.run.RunID || set.ProjectID != issueProjectID(t, f.a, f.in) {
		t.Fatalf("set = %+v, %v; want the story's, admitted, the first member's issue and run", set, err)
	}
	crs, err := f.a.Store.ListChangeSetChangeRequests(t.Context(), set.ID)
	if err != nil || len(crs) != 2 {
		t.Fatalf("members = %+v, %v; want both change requests", crs, err)
	}
	var ids []string
	for _, c := range f.q.calls {
		ids = append(ids, c.id)
		if e := c.arg.(QueueEntry); c.signal != MergeQueueEnqueueSignal || e.SetID != sub.SetID || !e.Hold || e.ReportTo != "change-sets/gc" {
			t.Errorf("call = %+v", c)
		}
	}
	if !slices.Equal(ids, []string{"merge-queue/" + f.in.Repo, "merge-queue/" + mobileRepo}) {
		t.Errorf("queues = %v, want each repository's own, in order", ids)
	}

	// A retry finds the same set.
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub); err != nil {
		t.Fatal(err)
	}
}

// A member whose issue left the queue meanwhile (canceled) makes the whole set
// stale: nobody takes a queue's head, and the reason names the issue.
func TestAdmitJointChangeSetWithAMemberThatLeft(t *testing.T) {
	f := newJointFixture(t)
	sub := f.formed(t)
	if _, err := f.a.Store.TransitionIssue(t.Context(), uuid.MustParse(f.mobile.IssueID), domain.IssueQueued, domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatal(err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(sub.SetID))
	if out.Admitted || out.Reason == "" || len(f.q.calls) != 0 || set.Status != domain.ChangeSetReleased {
		t.Fatalf("admit = %+v, calls %d, set %s", out, len(f.q.calls), set.Status)
	}
	if want := f.mobile.IssueKey; len(out.Reason) < len(want) || out.Reason[:len(want)] != want {
		t.Errorf("reason %q should name %s", out.Reason, want)
	}
}

// A member's issue is a member's run: the set waits for every issue of it, and
// says so when one is not queued any more.
func TestRecordJointChangeSetChecksEveryMember(t *testing.T) {
	f := newJointFixture(t)
	sub := f.formed(t)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub); err != nil {
		t.Fatal(err)
	}
	record := func() ChangeSetState {
		v, err := activityEnv(f.a).ExecuteActivity(f.a.RecordChangeSet, ChangeSetUpdate{SetID: sub.SetID, IssueID: sub.IssueID, Status: domain.ChangeSetMerging})
		if err != nil {
			t.Fatal(err)
		}
		var out ChangeSetState
		_ = v.Get(&out)
		return out
	}
	if s := record(); !s.IssueQueued {
		t.Fatalf("state = %+v, want both issues queued", s)
	}
	if _, err := f.a.Store.TransitionIssue(t.Context(), uuid.MustParse(f.mobile.IssueID), domain.IssueQueued, domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	if s := record(); s.IssueQueued {
		t.Fatalf("state = %+v, want the set not waited for: its second member was canceled", s)
	}
}

// D199: the members' merges leave their issues queued; the set's completion
// merges them all, and then asks for one release of the project that contains
// them.
func TestFinishJointChangeSetMergesTheIssuesAndAsksForTheRelease(t *testing.T) {
	f := newJointFixture(t)
	sub := f.formed(t)
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub); err != nil {
		t.Fatal(err)
	}
	f.q.calls = nil
	if _, err := f.a.Store.TransitionChangeSet(t.Context(), uuid.MustParse(sub.SetID), domain.ChangeSetMerging, ""); err != nil {
		t.Fatal(err)
	}
	for i, cr := range []domain.ChangeRequest{f.cr, f.mobCR} {
		if is, err := f.a.Store.RecordChangeRequestMerged(t.Context(), cr.ID, []string{"m1", "m2"}[i]); err != nil || is.Status != domain.IssueQueued {
			t.Fatalf("member %d: issue %s, %v; want queued until the set is merged", i, is.Status, err)
		}
	}
	fin := ChangeSetFinish{SetID: sub.SetID, Status: domain.ChangeSetMerged, Members: []MemberResult{
		{IssueID: f.in.IssueID, Repo: f.in.Repo, BaseBranch: "main", Merged: true, MergeSHA: "m1"},
		{IssueID: f.mobile.IssueID, Repo: mobileRepo, BaseBranch: "develop", Merged: true, MergeSHA: "m2"}}}
	for range 2 {
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishChangeSet, fin); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range f.members {
		if is, _ := f.a.Store.GetIssue(t.Context(), uuid.MustParse(id)); is.Status != domain.IssueMerged {
			t.Errorf("issue %s is %s, want merged", is.Key, is.Status)
		}
	}
	if len(f.q.calls) != 2 || f.q.calls[0].signal != ReleaseRequestSignal {
		t.Fatalf("calls = %+v, want the project's release asked for (once per attempt)", f.q.calls)
	}
}

// D199: a person merged one member's change request by hand before the group
// formed. Its part is handed over all the same, the set is admitted with the
// merged member left out of its queue, and the coordinator is told it is merged,
// so the other member does not wait for a set that can never form.
func TestJointChangeSetAdoptsAMemberMergedBeforeItsPartWasHandedOver(t *testing.T) {
	f := newJointFixture(t)
	if _, err := f.a.Store.RecordChangeRequestMerged(t.Context(), f.mobCR.ID, "by-hand"); err != nil {
		t.Fatal(err)
	}
	sub := f.formed(t) // the mobile client's part is submitted although its change request is merged
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatalf("AdmitChangeSet: %v", err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	want := []HandMerged{{IssueID: f.mobile.IssueID, MergeSHA: "by-hand"}}
	if !out.Admitted || !slices.Equal(out.Merged, want) {
		t.Fatalf("admit = %+v, want admitted with %+v merged", out, want)
	}
	if len(f.q.calls) != 1 || f.q.calls[0].id != "merge-queue/"+f.in.Repo {
		t.Fatalf("calls = %+v, want only the API on its queue", f.q.calls)
	}
}

// The same when the change request was merged after the part was handed over,
// which left its issue merged, not queued: the set is not stale for it.
func TestJointChangeSetAdoptsAMemberMergedAfterItsPartWasHandedOver(t *testing.T) {
	f := newJointFixture(t)
	sub := f.formed(t)
	if _, err := f.a.Store.RecordChangeRequestMerged(t.Context(), f.mobCR.ID, "by-hand"); err != nil {
		t.Fatal(err)
	}
	if is, _ := f.a.Store.GetIssue(t.Context(), uuid.MustParse(f.mobile.IssueID)); is.Status != domain.IssueMerged {
		t.Fatalf("issue %s, want merged by the hand merge", is.Status)
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatalf("AdmitChangeSet: %v", err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	if !out.Admitted || len(out.Merged) != 1 || out.Merged[0].IssueID != f.mobile.IssueID {
		t.Fatalf("admit = %+v, want admitted with the mobile client merged", out)
	}
	state, err := activityEnv(f.a).ExecuteActivity(f.a.RecordChangeSet, ChangeSetUpdate{SetID: sub.SetID, IssueID: sub.IssueID, Status: domain.ChangeSetMerging})
	if err != nil {
		t.Fatal(err)
	}
	var st ChangeSetState
	_ = state.Get(&st)
	if !st.IssueQueued {
		t.Errorf("state = %+v, want the set waited for: the merged member is not a reason to stop", st)
	}
}

// The ID of a set across issues is derived from its parts, so a retry makes the
// same set and a later round, whose members enqueue again, makes another.
func TestJointSetID(t *testing.T) {
	parts := []Participant{{IssueID: "a", RunID: "r1", StepID: "enqueue", Attempt: 1}, {IssueID: "b", RunID: "r2", StepID: "enqueue", Attempt: 1}}
	id := JointSetID("story", parts)
	if again := JointSetID("story", slices.Clone(parts)); again != id {
		t.Errorf("same parts: %s and %s", id, again)
	}
	next := slices.Clone(parts)
	next[1].Attempt = 2
	if JointSetID("story", next) == id || JointSetID("other", parts) == id {
		t.Error("another round or another story made the same set")
	}
}
