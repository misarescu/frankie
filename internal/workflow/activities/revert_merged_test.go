package activities

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sandbox"
)

const (
	revertHead = "cccccccccccccccccccccccccccccccccccccccc"
	mergedAt   = "dddddddddddddddddddddddddddddddddddddddd"
)

// finishRevertPods ends every created revert pod with the exit code and report,
// calling onCreate as the pod pushes its branch.
func finishRevertPods(kube *fake.Clientset, created *[]*corev1.Pod, exit int32, report string, onCreate func()) {
	kube.PrependReactor("create", "pods", func(act k8stesting.Action) (bool, runtime.Object, error) {
		p := act.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		*created = append(*created, p.DeepCopy())
		p.Status.Phase = corev1.PodSucceeded
		if exit != 0 {
			p.Status.Phase = corev1.PodFailed
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: sandbox.BranchRevertContainer,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Message: report}}}}
		if onCreate != nil {
			onCreate()
		}
		return false, p, nil
	})
}

// revertFixture is a set whose primary merged: the revert takes it back out.
type revertFixture struct {
	*setFixture
	setID string
	req   RevertRequest
	pods  []*corev1.Pod
}

func newRevertFixture(t *testing.T) *revertFixture {
	t.Helper()
	f := newSetFixture(t)
	setID := f.submit(t)
	f.q.calls = nil
	if _, err := f.a.Store.RecordChangeRequestMerged(t.Context(), f.cr.ID, mergedAt); err != nil {
		t.Fatal(err)
	}
	return &revertFixture{setFixture: f, setID: setID, req: RevertRequest{
		SetID: setID, Issue: f.in.ForRepo(f.in.Repos[0]), RunID: f.run.RunID, WorkflowID: "issue-gc-1", Coordinator: "change-sets/gc",
		StepRunID: f.step(t, "merge/Goodreads-Clone-revert", domain.StepAction), StepID: "merge/Goodreads-Clone-revert", Attempt: 1,
		Member: MemberResult{Repo: f.in.Repo, Dir: "Goodreads-Clone", BaseBranch: "main", ChangeRequestID: f.cr.ID.String(), Merged: true, MergeSHA: mergedAt, BaseSHA: queuedBase},
		Branch: f.run.Branch, Number: 9,
		Gates: []QueueGate{{StepID: "checks", Commands: []string{"mise run test"}}}, Method: domain.MergeSquash,
	}}
}

func (f *revertFixture) revert(t *testing.T, exit int32, report string, onCreate func()) (RevertResult, error) {
	t.Helper()
	kube := fake.NewClientset()
	finishRevertPods(kube, &f.pods, exit, report, onCreate)
	f.a.Kube = kube
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RevertMerged, f.req)
	var out RevertResult
	if err == nil {
		_ = v.Get(&out)
	}
	return out, err
}

func TestRevertBranch(t *testing.T) {
	if got := RevertBranch("agent/gc-1/add-search", mergedAt); got != "agent/gc-1/revert-add-search-dddddddddddd" {
		t.Errorf("RevertBranch = %q, want it beside the member's branch under the issue's own, named after the merge", got)
	}
	// A retried run of the issue merges and reverts again, at the same attempt
	// number and under the same branch name of the member, with another merge.
	if RevertBranch("agent/gc-1/add-search", mergedAt) == RevertBranch("agent/gc-1/add-search", revertHead) {
		t.Error("two merges of one branch share a revert branch")
	}
}

// M15 (D179): a merged member is taken back out by a pod that commits the
// revert on a new agent branch; a change request is opened for it, recorded
// as the revert of the member's, and put on the repository's queue like any
// other, without holding.
func TestRevertMerged(t *testing.T) {
	f := newRevertFixture(t)
	branch := RevertBranch(f.run.Branch, mergedAt)
	if f.run.Branch != "agent/"+f.in.IssueKey+"/add-search" {
		t.Fatalf("run branch = %s", f.run.Branch)
	}
	out, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, func() { f.prov.branches[branch] = revertHead })
	if err != nil || out.Outcome != RevertEnqueued || out.Number != 10 {
		t.Fatalf("revert = %+v, %v", out, err)
	}

	if len(f.pods) != 1 {
		t.Fatalf("pods = %d", len(f.pods))
	}
	env := map[string]string{}
	for _, e := range f.pods[0].Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["REVERT_BRANCH"] != branch || env["REVERT_BASE"] != "main" || env["REVERT_MERGE"] != mergedAt || env["REVERT_BEFORE"] != queuedBase ||
		env["REVERT_MESSAGE"] == "" || env["REVERT_URL"] != "http://cp:8081/git/"+f.in.Repo+".git" {
		t.Errorf("pod env = %v", env)
	}
	grant := decodeGrant(t, f.a.Signer, env["GIT_CONFIG_VALUE_0"])
	if grant.ReadOnly || grant.IssueKey != f.in.IssueKey || grant.Repo != f.in.Repo {
		t.Errorf("grant = %+v: the pod may push only the issue's branches in this repository", grant)
	}

	if len(f.prov.opened) != 1 || f.prov.opened[0]["head"] != branch || f.prov.opened[0]["base"] != "main" {
		t.Errorf("opened = %v", f.prov.opened)
	}
	crs, _ := f.a.Store.ListChangeRequestsForIssue(t.Context(), f.cr.IssueID)
	var revert *domain.ChangeRequest
	for i := range crs {
		if crs[i].Number == 10 {
			revert = &crs[i]
		}
	}
	if revert == nil || revert.RevertOf == nil || *revert.RevertOf != f.cr.ID || revert.ChangeSetID == nil || revert.ChangeSetID.String() != f.setID ||
		revert.Branch != branch || revert.HeadSHA != revertHead || revert.Status != string(domain.ChangeRequestOpen) {
		t.Fatalf("revert change request = %+v", revert)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(f.req.StepRunID))
	if step.Status != domain.ExecRunning || step.CommitSHA != revertHead || step.PodName != f.pods[0].Name {
		t.Errorf("step = %s at %q in %q", step.Status, step.CommitSHA, step.PodName)
	}

	if len(f.q.calls) != 1 {
		t.Fatalf("calls = %+v", f.q.calls)
	}
	c := f.q.calls[0]
	e := c.arg.(QueueEntry)
	if c.id != "merge-queue/"+f.in.Repo || c.signal != MergeQueueEnqueueSignal || e.ChangeRequestID != revert.ID.String() || e.Number != 10 || e.Branch != branch ||
		e.HeadSHA != revertHead || !e.Revert || e.Hold || e.SetID != f.setID || e.ReportTo != "change-sets/gc" || e.StepID != "merge/Goodreads-Clone-revert" ||
		e.WorkflowID != "issue-gc-1" || len(e.Gates) != 1 {
		t.Errorf("entry = %+v", e)
	}
	if e.Issue.BaseBranch != "main" || e.Issue.Repos != nil {
		t.Errorf("entry issue = %+v", e.Issue)
	}
}

// D228: a person's revert belongs to no change set: its change request
// stands alone, its entry reports to the revert's workflow, and the person's
// words end its commit message and its change request's text.
func TestRevertMergedOfAPerson(t *testing.T) {
	f := newRevertFixture(t)
	f.req.SetID, f.req.WorkflowID, f.req.Coordinator = "", "revert-x", "revert-x"
	f.req.Why = "Reverted from Frankie by mihai: search by ISBN broke the catalogue."
	branch := RevertBranch(f.run.Branch, mergedAt)
	out, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, func() { f.prov.branches[branch] = revertHead })
	if err != nil || out.Outcome != RevertEnqueued {
		t.Fatalf("revert = %+v, %v", out, err)
	}
	env := map[string]string{}
	for _, e := range f.pods[0].Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if !strings.HasSuffix(env["REVERT_MESSAGE"], f.req.Why) || strings.Contains(env["REVERT_MESSAGE"], "change set") {
		t.Errorf("commit message = %q", env["REVERT_MESSAGE"])
	}
	if body := fmt.Sprint(f.prov.opened[0]["body"]); !strings.HasSuffix(body, f.req.Why) || strings.Contains(body, "change set") {
		t.Errorf("change request text = %q", body)
	}
	crs, _ := f.a.Store.ListChangeRequestsForIssue(t.Context(), f.cr.IssueID)
	i := slices.IndexFunc(crs, func(c domain.ChangeRequest) bool { return c.Number == 10 })
	if i < 0 || crs[i].ChangeSetID != nil || crs[i].RevertOf == nil || *crs[i].RevertOf != f.cr.ID {
		t.Fatalf("revert change request = %+v", crs)
	}
	e := f.q.calls[0].arg.(QueueEntry)
	if e.SetID != "" || !e.Revert || e.Hold || e.OutcomeTarget() != "revert-x" {
		t.Errorf("entry = %+v", e)
	}
}

// The revert change request does not make the issue merged, and the reverted
// change request no longer counts as a repository's merge.
func TestRevertChangeRequestDoesNotMergeTheIssue(t *testing.T) {
	f := newRevertFixture(t)
	branch := RevertBranch(f.run.Branch, mergedAt)
	if _, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, func() { f.prov.branches[branch] = revertHead }); err != nil {
		t.Fatal(err)
	}
	crs, _ := f.a.Store.ListChangeRequestsForIssue(t.Context(), f.cr.IssueID)
	var revertID uuid.UUID
	for _, cr := range crs {
		if cr.Number == 10 {
			revertID = cr.ID
		}
	}
	// The set is reverted: the primary's merge is marked, then the revert merges.
	fin := ChangeSetFinish{SetID: f.setID, Status: domain.ChangeSetReverted, Members: []MemberResult{{Repo: f.in.Repo, ChangeRequestID: f.cr.ID.String(), Reverted: true}}}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishChangeSet, fin); err != nil {
		t.Fatal(err)
	}
	issue, err := f.a.Store.RecordChangeRequestMerged(t.Context(), revertID, "revert-merge")
	if err != nil || issue.Status != domain.IssueQueued {
		t.Fatalf("after the revert merged: %s, %v; want the issue still queued", issue.Status, err)
	}
	cr, _ := f.a.Store.GetChangeRequest(t.Context(), f.cr.ID)
	if cr.Status != string(domain.ChangeRequestReverted) {
		t.Errorf("reverted change request is %s", cr.Status)
	}
}

// A retry runs the pod again, which adopts the branch the first try pushed (it
// verifies the commit, see the script's tests), and opens no second revert.
func TestRevertMergedAdoptsTheBranchOfAnEarlierTry(t *testing.T) {
	f := newRevertFixture(t)
	f.prov.branches[RevertBranch(f.run.Branch, mergedAt)] = revertHead
	out, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, nil)
	if err != nil || out.Outcome != RevertEnqueued || len(f.pods) != 1 || len(f.prov.opened) != 1 {
		t.Fatalf("revert = %+v, %v, pods %d, opened %d", out, err, len(f.pods), len(f.prov.opened))
	}
	for range 2 { // and again: the change request is the same row
		if _, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, nil); err != nil {
			t.Fatal(err)
		}
	}
	crs, _ := f.a.Store.ListChangeRequestsForIssue(t.Context(), f.cr.IssueID)
	reverts := 0
	for _, cr := range crs {
		if cr.RevertOf != nil {
			reverts++
		}
	}
	if reverts != 1 {
		t.Errorf("%d revert change requests, want one", reverts)
	}
}

// A branch under the revert's name is not trusted because it exists: the pod
// decides whether it takes this merge out, and the head it reports must be the
// provider's.
func TestRevertMergedDoesNotTrustABranchTheProviderHasOtherwise(t *testing.T) {
	f := newRevertFixture(t)
	f.prov.branches[RevertBranch(f.run.Branch, mergedAt)] = "ffffffffffffffffffffffffffffffffffffffff" // a stale commit under the name
	// The pod replaced it with the revert and reports that; the provider still has the stale one.
	if _, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, nil); err == nil || len(f.prov.opened) != 0 {
		t.Fatalf("a stale branch was adopted: %v, opened %d", err, len(f.prov.opened))
	}
}

// What Frankie cannot revert is known before a pod runs.
func TestRevertMergedWhatIsNotKnown(t *testing.T) {
	t.Run("a rebase merge without the base it was made on", func(t *testing.T) {
		f := newRevertFixture(t)
		f.req.Member.BaseSHA, f.req.Method = "", domain.MergeRebase
		out, err := f.revert(t, 0, "", nil)
		if err != nil || out.Outcome != RevertFailed || out.Reason == "" || len(f.pods) != 0 {
			t.Fatalf("revert = %+v, %v, pods %d", out, err, len(f.pods))
		}
	})
	t.Run("a merge commit that is not known", func(t *testing.T) {
		f := newRevertFixture(t)
		f.req.Member.MergeSHA = ""
		out, err := f.revert(t, 0, "", nil)
		if err != nil || out.Outcome != RevertFailed || len(f.pods) != 0 {
			t.Fatalf("revert = %+v, %v, pods %d", out, err, len(f.pods))
		}
	})
	t.Run("a squash merge by a person has its first parent as the base", func(t *testing.T) {
		f := newRevertFixture(t)
		f.req.Member.BaseSHA = ""
		branch := RevertBranch(f.run.Branch, mergedAt)
		out, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, func() { f.prov.branches[branch] = revertHead })
		if err != nil || out.Outcome != RevertEnqueued || len(f.pods) != 1 {
			t.Fatalf("revert = %+v, %v, pods %d", out, err, len(f.pods))
		}
		for _, e := range f.pods[0].Spec.Containers[0].Env {
			if e.Name == "REVERT_BEFORE" && e.Value != "" {
				t.Errorf("REVERT_BEFORE = %q, want empty", e.Value)
			}
		}
	})
}

// What cannot be reverted by Frankie is reported, with the step failed and no
// change request opened.
func TestRevertMergedWhatCannotBeReverted(t *testing.T) {
	tests := []struct {
		name   string
		exit   int32
		report string
		want   string
	}{
		{"later changes conflict", sandbox.BranchRevertExitConflict, "conflict " + queuedBase + " web/App.jsx", RevertFailed},
		{"the merge is not in the history", sandbox.BranchRevertExitMissing, "missing " + mergedAt, RevertFailed},
		{"the base already holds the state before", sandbox.BranchRevertExitEmpty, "empty " + queuedBase, RevertNothing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRevertFixture(t)
			out, err := f.revert(t, tt.exit, tt.report, nil)
			if err != nil || out.Outcome != tt.want || out.Reason == "" {
				t.Fatalf("revert = %+v, %v", out, err)
			}
			step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(f.req.StepRunID))
			if step.Status != domain.ExecFailed || len(f.prov.opened) != 0 || len(f.q.calls) != 0 {
				t.Errorf("step %s, opened %d, queued %d", step.Status, len(f.prov.opened), len(f.q.calls))
			}
		})
	}
}

// A pod that reports a head the provider does not have is not believed.
func TestRevertMergedChecksTheReportedHead(t *testing.T) {
	f := newRevertFixture(t)
	if _, err := f.revert(t, 0, "reverted "+revertHead+" "+queuedBase, nil); err == nil || len(f.prov.opened) != 0 {
		t.Fatalf("a head the provider lacks was trusted: %v", err)
	}
}
