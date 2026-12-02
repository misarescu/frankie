package activities

import (
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

const mobileRepo = "misarescu/GoodreadsCloneMobile"

// setFixture is a run that changed both repositories: the primary's change
// request is the queue fixture's, the mobile client's is added.
type setFixture struct {
	*queueFixture
	q      *fakeStarter
	mobile domain.ChangeRequest
	req    SubmitSetRequest
}

func newSetFixture(t *testing.T) *setFixture {
	t.Helper()
	f := newQueueActivityFixture(t)
	q := &fakeStarter{}
	f.a.Queue, f.a.TaskQueue = q, "frankie"
	mobile, err := f.a.Store.UpsertChangeRequest(t.Context(), store.NewChangeRequest{IssueID: f.cr.IssueID, RunID: f.cr.RunID,
		Repo: mobileRepo, Number: 4, ProviderRef: "https://github.com/" + mobileRepo + "/pull/4", Branch: f.run.Branch, HeadSHA: queuedBase})
	if err != nil {
		t.Fatal(err)
	}
	mobileIn := f.in.ForRepo(RepoRef{FullName: mobileRepo, BaseBranch: "develop"})
	f.in.Repos = []RepoRef{{FullName: f.in.Repo, BaseBranch: "main", Primary: true}, {FullName: mobileRepo, BaseBranch: "develop"}}
	req := SubmitSetRequest{
		Issue: f.in, RunID: f.run.RunID, WorkflowID: "issue-gc-1",
		Members: []SubmitMember{
			{Issue: f.in.ForRepo(f.in.Repos[0]), Dir: "Goodreads-Clone", StepRunID: f.step(t, "merge/Goodreads-Clone", domain.StepAction), StepID: "merge/Goodreads-Clone", Attempt: 1, Branch: f.run.Branch, HeadSHA: queuedHead},
			{Issue: mobileIn, Dir: "GoodreadsCloneMobile", StepRunID: f.step(t, "merge/GoodreadsCloneMobile", domain.StepAction), StepID: "merge/GoodreadsCloneMobile", Attempt: 1, Branch: f.run.Branch, HeadSHA: queuedBase},
		},
		Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run test"}}}, Method: domain.MergeSquash,
	}
	return &setFixture{queueFixture: f, q: q, mobile: mobile, req: req}
}

func (f *setFixture) submit(t *testing.T) string {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.SubmitChangeSet, f.req)
	if err != nil {
		t.Fatalf("SubmitChangeSet: %v", err)
	}
	var id string
	_ = v.Get(&id)
	return id
}

// D190: the set is of the project of its issue, not of the project a repository
// of the run belongs to: the repository the input names may be linked by
// several.
func TestSubmitChangeSetIsOfTheIssuesProject(t *testing.T) {
	f := newSetFixture(t)
	f.req.Issue.Repo = mobileRepo
	setID := f.submit(t)
	set, err := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
	if err != nil || set.ProjectID != issueProjectID(t, f.a, f.in) {
		t.Errorf("set = %+v, %v; want the issue's project", set, err)
	}
	if len(f.q.calls) != 1 || f.q.calls[0].id != "change-sets/gc" {
		t.Errorf("calls = %+v, want the issue's project's coordinator", f.q.calls)
	}
}

// M15 (D179): the run's change requests are recorded as one set and handed to
// the project's coordinator, members in the declared order, each entry holding
// and reporting to the coordinator; the issue is queued and a retry makes no
// second set.
func TestSubmitChangeSet(t *testing.T) {
	f := newSetFixture(t)
	setID := f.submit(t)

	set, err := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
	if err != nil || set.Status != domain.ChangeSetPending || set.IssueID != f.cr.IssueID || set.RunID != f.cr.RunID || set.ProjectID != issueProjectID(t, f.a, f.in) {
		t.Fatalf("set = %+v, %v", set, err)
	}
	crs, _ := f.a.Store.ListChangeRequestsForIssue(t.Context(), f.cr.IssueID)
	for _, cr := range crs {
		if cr.ChangeSetID == nil || cr.ChangeSetID.String() != setID {
			t.Errorf("change request %s of %s is in set %v, want %s", cr.ID, cr.Repo, cr.ChangeSetID, setID)
		}
	}
	issue, _ := f.a.Store.GetIssue(t.Context(), uuid.MustParse(f.in.IssueID))
	if issue.Status != domain.IssueQueued {
		t.Errorf("issue %s, want queued", issue.Status)
	}
	for i, m := range f.req.Members {
		step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(m.StepRunID))
		if step.Status != domain.ExecRunning || step.CommitSHA != m.HeadSHA {
			t.Errorf("member %d step = %s at %q", i, step.Status, step.CommitSHA)
		}
	}

	if len(f.q.calls) != 1 {
		t.Fatalf("calls = %+v", f.q.calls)
	}
	c := f.q.calls[0]
	if c.id != "change-sets/gc" || c.signal != ChangeSetSubmitSignal || c.opts.ID != c.id || c.opts.TaskQueue != "frankie" || c.workflow != "ChangeSets" ||
		c.input.(ChangeSetsInput).Project != "gc" {
		t.Fatalf("call = %+v", c)
	}
	sub := c.arg.(ChangeSetSubmission)
	if sub.SetID != setID || sub.Coordinator != c.id || sub.WorkflowID != "issue-gc-1" || sub.StepID != "merge/Goodreads-Clone" || sub.Attempt != 1 || len(sub.Members) != 2 {
		t.Fatalf("submission = %+v", sub)
	}
	for i, want := range []struct {
		repo, dir, base string
		cr              domain.ChangeRequest
	}{{f.in.Repo, "Goodreads-Clone", "main", f.cr}, {mobileRepo, "GoodreadsCloneMobile", "develop", f.mobile}} {
		m, e := sub.Members[i], sub.Members[i].Entry
		if m.Repo != want.repo || m.Dir != want.dir || e.Issue.BaseBranch != want.base || e.Issue.Repo != want.repo || e.Issue.Repos != nil ||
			e.ChangeRequestID != want.cr.ID.String() || e.Number != want.cr.Number || e.SetID != setID || !e.Hold || e.Revert || e.ReportTo != c.id ||
			e.WorkflowID != "issue-gc-1" || len(e.Gates) != 1 || e.Method != domain.MergeSquash {
			t.Errorf("member %d = %+v", i, m)
		}
	}

	// A retry signals again and finds the same set.
	if again := f.submit(t); again != setID || len(f.q.calls) != 2 {
		t.Errorf("retry made set %s (%d calls), want %s", again, len(f.q.calls), setID)
	}
}

func TestSubmitChangeSetFails(t *testing.T) {
	t.Run("a member without an open change request", func(t *testing.T) {
		f := newSetFixture(t)
		if err := f.a.Store.RecordChangeRequestClosed(t.Context(), f.mobile.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.SubmitChangeSet, f.req); err == nil || len(f.q.calls) != 0 {
			t.Fatalf("submitted a set with a closed change request: %v", err)
		}
	})
	t.Run("one change request is no set", func(t *testing.T) {
		f := newSetFixture(t)
		f.req.Members = f.req.Members[:1]
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.SubmitChangeSet, f.req); err == nil {
			t.Fatal("a set of one was submitted")
		}
	})
	t.Run("no queue configured", func(t *testing.T) {
		f := newSetFixture(t)
		f.a.Queue = nil
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.SubmitChangeSet, f.req); err == nil {
			t.Fatal("submitted without a queue")
		}
	})
}

func (f *setFixture) admit(t *testing.T) AdmitResult {
	t.Helper()
	setID := f.submit(t)
	sub := f.q.calls[len(f.q.calls)-1].arg.(ChangeSetSubmission)
	f.q.calls = nil
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatalf("AdmitChangeSet: %v", err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	if out.Admitted {
		if set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID)); set.Status != domain.ChangeSetAdmitted {
			t.Errorf("set %s, want admitted", set.Status)
		}
	}
	return out
}

// M15 (D179): admitting a set puts every member on its own repository's queue,
// each as the entry the submission carries.
func TestAdmitChangeSet(t *testing.T) {
	f := newSetFixture(t)
	if out := f.admit(t); !out.Admitted {
		t.Fatalf("admit = %+v", out)
	}
	var ids []string
	for _, c := range f.q.calls {
		ids = append(ids, c.id)
		if e := c.arg.(QueueEntry); c.signal != MergeQueueEnqueueSignal || e.SetID == "" || !e.Hold || e.ReportTo != "change-sets/gc" {
			t.Errorf("call = %+v", c)
		}
	}
	if !slices.Equal(ids, []string{"merge-queue/" + f.in.Repo, "merge-queue/" + mobileRepo}) {
		t.Errorf("queues = %v, want each repository's own, in order", ids)
	}
}

// An issue that left the queue (canceled) while its set waited for admission
// takes no queue's head: the set is released instead.
func TestAdmitChangeSetIssueLeft(t *testing.T) {
	f := newSetFixture(t)
	setID := f.submit(t)
	sub := f.q.calls[0].arg.(ChangeSetSubmission)
	f.q.calls = nil
	if _, err := f.a.Store.TransitionIssue(t.Context(), uuid.MustParse(f.in.IssueID), domain.IssueQueued, domain.IssueRunning); err != nil {
		t.Fatal(err)
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatal(err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
	if out.Admitted || out.Reason == "" || len(f.q.calls) != 0 || set.Status != domain.ChangeSetReleased {
		t.Fatalf("admit = %+v, calls %d, set %s", out, len(f.q.calls), set.Status)
	}
}

// A set a retried issue's earlier run handed over, and left pending behind
// another set, is stale: the issue is queued again, by its new run, and the old
// set must take no queue's head for it.
func TestAdmitChangeSetOfARunThatIsNotTheIssuesAny(t *testing.T) {
	f := newSetFixture(t)
	setID := f.submit(t)
	sub := f.q.calls[0].arg.(ChangeSetSubmission)
	f.q.calls = nil
	// The run ended, the issue was retried and queued again by another run.
	if _, err := f.a.Store.TransitionRun(t.Context(), uuid.MustParse(sub.RunID), domain.ExecRunning, domain.ExecCanceled); err != nil {
		t.Fatal(err)
	}
	newRun, err := f.a.Store.CreateRun(t.Context(), store.NewRun{IssueID: f.cr.IssueID, WorkflowSnapshot: []byte(`{}`), WorkflowVersion: "v1", TemporalWorkflowID: "issue-gc-1-again", TemporalRunID: "temporal-again"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionRun(t.Context(), newRun.ID, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.AdmitChangeSet, sub)
	if err != nil {
		t.Fatal(err)
	}
	var out AdmitResult
	_ = v.Get(&out)
	set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
	if out.Admitted || out.Reason == "" || len(f.q.calls) != 0 || set.Status != domain.ChangeSetReleased {
		t.Fatalf("admit = %+v, calls %d, set %s: a stale set was admitted", out, len(f.q.calls), set.Status)
	}
}

// A run that could not hand its set over ends it, so it is not pending for ever
// (invariant 8); one that was never recorded, or that ended, is left alone.
func TestReleaseChangeSet(t *testing.T) {
	f := newSetFixture(t)
	setID := f.submit(t)
	first := f.req.Members[0]
	req := ReleaseSetRequest{RunID: f.run.RunID, StepID: first.StepID, Attempt: first.Attempt, Reason: "submitting failed"}
	for range 2 {
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.ReleaseChangeSet, req); err != nil {
			t.Fatal(err)
		}
	}
	set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
	if set.Status != domain.ChangeSetReleased || set.Reason != "submitting failed" {
		t.Errorf("set = %s (%s)", set.Status, set.Reason)
	}
	// A set the run never recorded is nothing to release.
	req.Attempt = 99
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.ReleaseChangeSet, req); err != nil {
		t.Errorf("an unknown set: %v", err)
	}
	// One that merged keeps its status.
	g := newSetFixture(t)
	mergedID := g.submit(t)
	if _, err := g.a.Store.TransitionChangeSet(t.Context(), uuid.MustParse(mergedID), domain.ChangeSetMerged, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := activityEnv(g.a).ExecuteActivity(g.a.ReleaseChangeSet, ReleaseSetRequest{RunID: g.run.RunID, StepID: g.req.Members[0].StepID, Attempt: 1, Reason: "late"}); err != nil {
		t.Fatal(err)
	}
	if set, _ := g.a.Store.GetChangeSet(t.Context(), uuid.MustParse(mergedID)); set.Status != domain.ChangeSetMerged {
		t.Errorf("a merged set became %s", set.Status)
	}
}

// RecordChangeSet moves the set along and says whether its issue still waits;
// an ended set keeps its status.
func TestRecordChangeSet(t *testing.T) {
	f := newSetFixture(t)
	setID := f.submit(t)
	record := func(status domain.ChangeSetStatus) ChangeSetState {
		v, err := activityEnv(f.a).ExecuteActivity(f.a.RecordChangeSet, ChangeSetUpdate{SetID: setID, IssueID: f.in.IssueID, Status: status, Reason: "why"})
		if err != nil {
			t.Fatal(err)
		}
		var out ChangeSetState
		_ = v.Get(&out)
		return out
	}
	if s := record(domain.ChangeSetMerging); s.Status != domain.ChangeSetMerging || !s.IssueQueued {
		t.Errorf("state = %+v", s)
	}
	if _, err := f.a.Store.TransitionIssue(t.Context(), uuid.MustParse(f.in.IssueID), domain.IssueQueued, domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	if s := record(domain.ChangeSetReleased); s.Status != domain.ChangeSetReleased || s.IssueQueued {
		t.Errorf("state = %+v, want released and the issue no longer queued", s)
	}
	if s := record(domain.ChangeSetMerging); s.Status != domain.ChangeSetReleased {
		t.Errorf("an ended set went back to %s", s.Status)
	}
}

// FinishChangeSet is where a merged set is complete: it asks for the primary's
// release, which a member's merge never does, and only once. Reverted members'
// change requests are marked reverted.
func TestFinishChangeSet(t *testing.T) {
	t.Run("merged asks for the primary's release", func(t *testing.T) {
		f := newSetFixture(t)
		setID := f.submit(t)
		f.q.calls = nil
		fin := ChangeSetFinish{SetID: setID, Status: domain.ChangeSetMerged, Members: []MemberResult{
			{Repo: f.in.Repo, BaseBranch: "main", Merged: true, MergeSHA: "m1"}, {Repo: mobileRepo, BaseBranch: "develop", Merged: true, MergeSHA: "m2"}}}
		for range 2 {
			if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishChangeSet, fin); err != nil {
				t.Fatal(err)
			}
		}
		set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
		if set.Status != domain.ChangeSetMerged {
			t.Errorf("set %s", set.Status)
		}
		// Neither repository is linked as a member in this fixture, so the first asks; a retry asks again.
		if len(f.q.calls) != 2 || f.q.calls[0].id != "release/"+f.in.Repo || !reflect.DeepEqual(f.q.calls[0].arg, ReleaseRequest{SHA: "m1", BaseBranch: "main", ProjectID: issueProjectID(t, f.a, f.in).String()}) {
			t.Errorf("calls = %+v", f.q.calls)
		}
	})
	t.Run("a project of several repositories releases every member's commit", func(t *testing.T) {
		a, q := twoRepoProject(t, map[string]string{"acme/app:main": "app-head", "acme/mobile:main": "mobile-head"})
		// The mobile client merges first, as when a project declares it so; the release is the primary's.
		err := a.releaseChangeSet(t.Context(), primaryProject(t, a), []MemberResult{
			{Repo: "acme/mobile", BaseBranch: "main", Merged: true, MergeSHA: "m1"}, {Repo: "acme/app", BaseBranch: "main", Merged: true, MergeSHA: "m2"}})
		want := ReleaseRequest{SHA: "m2", BaseBranch: "main", Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "m2"}, {Repo: "acme/mobile", SHA: "m1"}}, ProjectID: primaryProject(t, a).ID.String()}
		if err != nil || len(q.calls) != 1 || q.calls[0].id != "release/acme/app" || !reflect.DeepEqual(q.calls[0].arg, want) {
			t.Fatalf("calls = %+v, %v; want one request %+v", q.calls, err, want)
		}
	})
	t.Run("a set that changed only a member releases the primary's head", func(t *testing.T) {
		a, q := twoRepoProject(t, map[string]string{"acme/app:main": "app-head", "acme/mobile:main": "mobile-head"})
		err := a.releaseChangeSet(t.Context(), primaryProject(t, a), []MemberResult{{Repo: "acme/mobile", BaseBranch: "main", Merged: true, MergeSHA: "m1"}})
		want := ReleaseRequest{SHA: "app-head", BaseBranch: "main", Commits: []domain.ReleaseCommit{{Repo: "acme/app", SHA: "app-head"}, {Repo: "acme/mobile", SHA: "m1"}}, ProjectID: primaryProject(t, a).ID.String()}
		if err != nil || len(q.calls) != 1 || q.calls[0].id != "release/acme/app" || !reflect.DeepEqual(q.calls[0].arg, want) {
			t.Fatalf("calls = %+v, %v; want one request %+v", q.calls, err, want)
		}
	})
	t.Run("reverted marks the merged change request reverted", func(t *testing.T) {
		f := newSetFixture(t)
		setID := f.submit(t)
		f.q.calls = nil
		if _, err := f.a.Store.RecordChangeRequestMerged(t.Context(), f.cr.ID, "m1"); err != nil {
			t.Fatal(err)
		}
		fin := ChangeSetFinish{SetID: setID, Status: domain.ChangeSetReverted, Reason: "refused", Members: []MemberResult{
			{Repo: f.in.Repo, ChangeRequestID: f.cr.ID.String(), Reverted: true}, {Repo: mobileRepo, ChangeRequestID: f.mobile.ID.String()}}}
		for range 2 {
			if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishChangeSet, fin); err != nil {
				t.Fatal(err)
			}
		}
		cr, _ := f.a.Store.GetChangeRequest(t.Context(), f.cr.ID)
		mobile, _ := f.a.Store.GetChangeRequest(t.Context(), f.mobile.ID)
		set, _ := f.a.Store.GetChangeSet(t.Context(), uuid.MustParse(setID))
		if cr.Status != string(domain.ChangeRequestReverted) || mobile.Status != string(domain.ChangeRequestOpen) || set.Status != domain.ChangeSetReverted || set.Reason != "refused" {
			t.Errorf("primary %s, mobile %s, set %s (%s)", cr.Status, mobile.Status, set.Status, set.Reason)
		}
		if len(f.q.calls) != 0 {
			t.Errorf("a reverted set asked for a release: %+v", f.q.calls)
		}
	})
}
