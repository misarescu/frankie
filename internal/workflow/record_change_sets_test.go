//go:build record

// Records ChangeSets and MergeQueue histories of change sets (M15, D179) for
// the replay tests, and runs the protocol on a real Temporal server: a
// coordinator and one queue per repository, signaling each other. It needs a
// Temporal dev server; see record_test.go.
//
//	temporal server start-dev --headless --port 7266
//	FRANKIE_RECORD_TEMPORAL=localhost:7266 mise exec -- go test -tags record ./internal/workflow -run TestRecordChangeSetHistories
package workflow

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// setStub answers for the Activities of a change set recording: the queue's
// (checks that pass, a conflict or a refusal in the repository it names) and the
// coordinator's, which put entries on the queues through the real client.
type setStub struct {
	*stubActivities
	c         client.Client
	taskQueue string

	mu sync.Mutex
	// conflictRepo's branch update conflicts; refuseRepo's change request is
	// refused when the queue merges it.
	conflictRepo, refuseRepo string
	// handMerged is the issue whose change request a person merged before the
	// set was formed (D199): it takes no queue.
	handMerged string
	merges     []string // "<repo> <number>" in the order the merges happened
	admitted   []string
	finished   []activities.ChangeSetFinish
	reverts    []activities.RevertRequest
	restores   []activities.RestoreRequest
}

func (s *setStub) CheckQueueEntry(context.Context, activities.IssueRunInput, int) (activities.QueueEntryState, error) {
	return activities.QueueEntryState{Queued: true, ChangeRequest: domain.ChangeRequestOpen}, nil
}

func (s *setStub) UpdateBranch(_ context.Context, req activities.BranchUpdateRequest) (activities.BranchUpdateResult, error) {
	if req.Issue.Repo == s.conflictRepo {
		return activities.BranchUpdateResult{Outcome: activities.BranchConflict, BaseSHA: fmt.Sprintf("%040d", 200), Conflicts: []string{"web/App.jsx"}}, nil
	}
	return activities.BranchUpdateResult{Outcome: activities.BranchUpToDate, HeadSHA: req.HeadSHA, BaseSHA: fmt.Sprintf("%040d", 200)}, nil
}

func (s *setStub) MergeQueued(_ context.Context, req activities.QueueMergeRequest) (activities.QueueMergeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Issue.Repo == s.refuseRepo && req.Number == 9 {
		return activities.QueueMergeResult{Outcome: activities.QueueRefused, Reason: "branch protection"}, nil
	}
	s.merges = append(s.merges, fmt.Sprintf("%s %d", req.Issue.Repo, req.Number))
	return activities.QueueMergeResult{Outcome: activities.QueueMerged, MergeSHA: fmt.Sprintf("%040d", 300+len(s.merges))}, nil
}

func (s *setStub) queue(ctx context.Context, e QueueEntry) error {
	id := MergeQueueWorkflowID(e.Issue.Repo)
	_, err := s.c.SignalWithStartWorkflow(ctx, id, MergeQueueEnqueueSignal, e,
		client.StartWorkflowOptions{ID: id, TaskQueue: s.taskQueue}, MergeQueue, MergeQueueInput{Repo: e.Issue.Repo})
	return err
}

func (s *setStub) AdmitChangeSet(ctx context.Context, sub ChangeSetSubmission) (activities.AdmitResult, error) {
	s.mu.Lock()
	s.admitted = append(s.admitted, sub.SetID)
	s.mu.Unlock()
	res := activities.AdmitResult{Admitted: true}
	for _, m := range sub.Members {
		if m.Entry.Issue.IssueID == s.handMerged {
			res.Merged = append(res.Merged, activities.HandMerged{IssueID: s.handMerged, MergeSHA: fmt.Sprintf("%040d", 400)})
			continue
		}
		if err := s.queue(ctx, m.Entry); err != nil {
			return activities.AdmitResult{}, err
		}
	}
	return res, nil
}

func (s *setStub) RecordChangeSet(_ context.Context, up activities.ChangeSetUpdate) (activities.ChangeSetState, error) {
	return activities.ChangeSetState{Status: up.Status, IssueQueued: true}, nil
}

func (s *setStub) FinishChangeSet(_ context.Context, fin activities.ChangeSetFinish) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = append(s.finished, fin)
	return nil
}

func (s *setStub) RevertMerged(ctx context.Context, req activities.RevertRequest) (activities.RevertResult, error) {
	s.mu.Lock()
	s.reverts = append(s.reverts, req)
	s.mu.Unlock()
	err := s.queue(ctx, QueueEntry{
		Issue: req.Issue, RunID: req.RunID, WorkflowID: req.WorkflowID, StepID: req.StepID, Attempt: req.Attempt,
		ChangeRequestID: "0198f2a4-4444-7000-8000-0000000000aa", Number: 10, Branch: activities.RevertBranch(req.Branch, req.Member.MergeSHA),
		HeadSHA: fmt.Sprintf("%040d", 9), Gates: req.Gates, Method: req.Method, Title: "Revert " + req.Issue.IssueKey,
		SetID: req.SetID, Revert: true, ReportTo: req.Coordinator,
	})
	return activities.RevertResult{Outcome: activities.RevertEnqueued, ChangeRequestID: "0198f2a4-4444-7000-8000-0000000000aa", Number: 10}, err
}

func (s *setStub) RestoreBranch(_ context.Context, req activities.RestoreRequest) (activities.RestoreResult, error) {
	s.mu.Lock()
	s.restores = append(s.restores, req)
	s.mu.Unlock()
	return activities.RestoreResult{Outcome: activities.RestoreDone, HeadSHA: fmt.Sprintf("%040d", 700)}, nil
}

// setRig is a worker for the coordinator and the queues of one scenario, with
// repositories and a project of its own so scenarios do not meet.
type setRig struct {
	t       *testing.T
	c       client.Client
	stub    *setStub
	api     string
	web     string
	project string
}

func newSetRig(t *testing.T, c client.Client, name string) *setRig {
	t.Helper()
	suffix := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
	r := &setRig{t: t, c: c, api: "misarescu/api-" + suffix, web: "misarescu/web-" + suffix, project: "gc-" + suffix}
	r.stub = &setStub{stubActivities: &stubActivities{failGate: func(activities.GateRequest) bool { return false }}, c: c}
	r.stub.taskQueue = "record-sets-" + suffix
	w := worker.New(c, r.stub.taskQueue, worker.Options{})
	w.RegisterWorkflow(MergeQueue)
	w.RegisterWorkflow(ChangeSets)
	w.RegisterActivity(r.stub)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Stop)
	return r
}

// submission is a set of one issue across the api and the web client, in that order.
func (r *setRig) submission(issue string) ChangeSetSubmission {
	coordinator := ChangeSetsWorkflowID(r.project)
	sub := ChangeSetSubmission{SetID: "set-" + issue, Coordinator: coordinator, IssueID: "issue-" + issue, IssueKey: issue, RunID: testRun.RunID,
		WorkflowID: "issue-" + issue + "-gone", StepID: "merge/api", Attempt: 1}
	for i, repo := range []string{r.api, r.web} {
		in := testInput
		in.IssueKey, in.Repo, in.BaseBranch = issue, repo, "main"
		dir := []string{"api", "web"}[i]
		sub.Members = append(sub.Members, activities.SetMember{Repo: repo, Dir: dir, Entry: QueueEntry{
			Issue: in, RunID: sub.RunID, WorkflowID: sub.WorkflowID, StepID: "merge/" + dir, Attempt: 1,
			ChangeRequestID: fmt.Sprintf("0198f2a4-4444-7000-8000-%012d", i+1), Number: 9, Branch: "agent/" + issue + "/x", HeadSHA: fmt.Sprintf("%040d", i+1),
			Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run lint", "mise run test"}}}, Method: domain.MergeSquash,
			Title: issue + ": Add search (#9)", SetID: sub.SetID, Hold: true, ReportTo: coordinator,
		}})
	}
	return sub
}

// jointPart is the part of a set across the sub-issues gc-1 (the api) and gc-2
// (the web client) that the run of issue hands over (M15.1, D199).
func (r *setRig) jointPart(issue, repo string, position int) ChangeSetSubmission {
	coordinator := ChangeSetsWorkflowID(r.project)
	in := testInput
	in.IssueID, in.IssueKey, in.Repo, in.BaseBranch = "id-"+issue, issue, repo, "main"
	n := position
	return ChangeSetSubmission{Coordinator: coordinator, IssueID: in.IssueID, IssueKey: issue, RunID: "run-" + issue, WorkflowID: "issue-" + issue + "-gone",
		StepID: "enqueue", Attempt: 1,
		Joint: &activities.JointSubmission{StoryID: "story", Members: []string{"id-gc-1", "id-gc-2"}, Position: position},
		Members: []activities.SetMember{{Repo: repo, Entry: QueueEntry{
			Issue: in, RunID: "run-" + issue, WorkflowID: "issue-" + issue + "-gone", StepID: "enqueue", Attempt: 1,
			ChangeRequestID: fmt.Sprintf("0198f2a4-4444-7000-8000-%012d", n), Number: 9, Branch: "agent/" + issue + "/x", HeadSHA: fmt.Sprintf("%040d", n),
			Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run lint", "mise run test"}}}, Method: domain.MergeSquash,
			Title: issue + ": Add search (#9)",
		}}}}
}

// run submits the sets to the project's coordinator, one right after the other,
// and waits for it to finish.
func (r *setRig) run(subs ...ChangeSetSubmission) client.WorkflowRun {
	r.t.Helper()
	id := ChangeSetsWorkflowID(r.project)
	var run client.WorkflowRun
	for _, sub := range subs {
		var err error
		run, err = r.c.SignalWithStartWorkflow(r.t.Context(), id, activities.ChangeSetSubmitSignal, sub,
			client.StartWorkflowOptions{ID: id, TaskQueue: r.stub.taskQueue}, ChangeSets, ChangeSetsInput{Project: r.project})
		if err != nil {
			r.t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 2*time.Minute)
	defer cancel()
	if err := run.Get(ctx, nil); err != nil {
		r.t.Fatal(err)
	}
	return run
}

// queueRun is the latest run of the queue of repo.
func (r *setRig) queueRun(repo string) client.WorkflowRun {
	return r.c.GetWorkflow(r.t.Context(), MergeQueueWorkflowID(repo), "")
}

func TestRecordChangeSetHistories(t *testing.T) {
	addr := os.Getenv("FRANKIE_RECORD_TEMPORAL")
	if addr == "" {
		t.Skip("FRANKIE_RECORD_TEMPORAL is not set")
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	t.Run("a set merges in order", func(t *testing.T) {
		r := newSetRig(t, c, "merged")
		run := r.run(r.submission("gc-1"))
		writeHistory(t, c, run, "change_sets_merged.json")
		if want := []string{r.api + " 9", r.web + " 9"}; !slices.Equal(r.stub.merges, want) {
			t.Fatalf("merges = %v, want %v", r.stub.merges, want)
		}
		if len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetMerged {
			t.Fatalf("finished = %+v", r.stub.finished)
		}
		writeHistory(t, c, r.queueRun(r.api), "merge_queue_set_member_merged.json")
	})

	t.Run("a red member releases the other", func(t *testing.T) {
		r := newSetRig(t, c, "red")
		r.stub.conflictRepo = r.web
		run := r.run(r.submission("gc-1"))
		writeHistory(t, c, run, "change_sets_red_member.json")
		if len(r.stub.merges) != 0 || len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetReleased {
			t.Fatalf("merges %v, finished %+v", r.stub.merges, r.stub.finished)
		}
		writeHistory(t, c, r.queueRun(r.api), "merge_queue_set_member_released.json")
	})

	t.Run("a refused merge after the first reverts it", func(t *testing.T) {
		r := newSetRig(t, c, "reverted")
		r.stub.refuseRepo = r.web
		run := r.run(r.submission("gc-1"))
		writeHistory(t, c, run, "change_sets_reverted.json")
		if len(r.stub.reverts) != 1 || len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetReverted {
			t.Fatalf("reverts %d, finished %+v", len(r.stub.reverts), r.stub.finished)
		}
		if want := []string{r.api + " 9", r.api + " 10"}; !slices.Equal(r.stub.merges, want) {
			t.Fatalf("merges = %v, want the api's change and its revert %v", r.stub.merges, want)
		}
	})

	t.Run("a refused merge reverts the first and puts its branch back", func(t *testing.T) {
		r := newSetRig(t, c, "restored")
		r.stub.refuseRepo = r.web
		sub := r.submission("gc-1")
		for i := range sub.Members {
			sub.Members[i].Entry.Method = domain.MergeCommit
		}
		run := r.run(sub)
		writeHistory(t, c, run, "change_sets_reverted_restored.json")
		if len(r.stub.restores) != 1 || len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetReverted {
			t.Fatalf("restores %d, finished %+v", len(r.stub.restores), r.stub.finished)
		}
		if m := r.stub.finished[0].Members[0]; m.RestoredHead != fmt.Sprintf("%040d", 700) {
			t.Fatalf("member = %+v", m)
		}
	})

	t.Run("a set across issues merges once both parts are in", func(t *testing.T) {
		r := newSetRig(t, c, "joint")
		// The web client's run is first at its merge step; the api's follows.
		run := r.run(r.jointPart("gc-2", r.web, 2), r.jointPart("gc-1", r.api, 1))
		writeHistory(t, c, run, "change_sets_joint_merged.json")
		if want := []string{r.api + " 9", r.web + " 9"}; !slices.Equal(r.stub.merges, want) {
			t.Fatalf("merges = %v, want %v", r.stub.merges, want)
		}
		if len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetMerged || len(r.stub.finished[0].Members) != 2 {
			t.Fatalf("finished = %+v", r.stub.finished)
		}
	})

	t.Run("a set across issues takes a member merged by hand as merged", func(t *testing.T) {
		r := newSetRig(t, c, "jointhand")
		r.stub.handMerged = "id-gc-2"
		run := r.run(r.jointPart("gc-1", r.api, 1), r.jointPart("gc-2", r.web, 2))
		writeHistory(t, c, run, "change_sets_joint_hand_merged.json")
		if want := []string{r.api + " 9"}; !slices.Equal(r.stub.merges, want) {
			t.Fatalf("merges = %v, want only the api's: the web client's was merged by hand", r.stub.merges)
		}
		if len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetMerged || !r.stub.finished[0].Members[1].Merged {
			t.Fatalf("finished = %+v", r.stub.finished)
		}
	})

	t.Run("a red member of a set across issues releases the other", func(t *testing.T) {
		r := newSetRig(t, c, "jointred")
		r.stub.conflictRepo = r.web
		run := r.run(r.jointPart("gc-1", r.api, 1), r.jointPart("gc-2", r.web, 2))
		writeHistory(t, c, run, "change_sets_joint_red_member.json")
		if len(r.stub.merges) != 0 || len(r.stub.finished) != 1 || r.stub.finished[0].Status != domain.ChangeSetReleased {
			t.Fatalf("merges %v, finished %+v", r.stub.merges, r.stub.finished)
		}
	})

	t.Run("two sets on the same repositories both merge", func(t *testing.T) {
		r := newSetRig(t, c, "two")
		run := r.run(r.submission("gc-1"), r.submission("gc-2"))
		writeHistory(t, c, run, "change_sets_two_sets.json")
		if want := []string{r.api + " 9", r.web + " 9", r.api + " 9", r.web + " 9"}; !slices.Equal(r.stub.merges, want) {
			t.Fatalf("merges = %v, want %v", r.stub.merges, want)
		}
		if len(r.stub.finished) != 2 {
			t.Fatalf("finished = %+v", r.stub.finished)
		}
	})
}
