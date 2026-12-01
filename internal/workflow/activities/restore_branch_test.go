package activities

import (
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sandbox"
)

const restoredHead = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

type restoreFixture struct {
	*setFixture
	req  RestoreRequest
	pods []*corev1.Pod
}

func newRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := newSetFixture(t)
	f.submit(t)
	return &restoreFixture{setFixture: f, req: RestoreRequest{
		Issue: f.in.ForRepo(f.in.Repos[0]), RunID: f.run.RunID,
		StepRunID: f.step(t, "merge/Goodreads-Clone-restore", domain.StepAction), StepID: "merge/Goodreads-Clone-restore", Attempt: 1,
		Member: MemberResult{Repo: f.in.Repo, Dir: "Goodreads-Clone", BaseBranch: "main", Merged: true, Reverted: true, MergeSHA: mergedAt, BaseSHA: queuedBase},
		Branch: f.run.Branch, Number: 9, Method: domain.MergeSquash,
	}}
}

func (f *restoreFixture) restore(t *testing.T, exit int32, report string, onCreate func()) (RestoreResult, error) {
	t.Helper()
	kube := fake.NewClientset()
	kube.PrependReactor("create", "pods", func(act k8stesting.Action) (bool, runtime.Object, error) {
		p := act.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		f.pods = append(f.pods, p.DeepCopy())
		p.Status.Phase = corev1.PodSucceeded
		if exit != 0 {
			p.Status.Phase = corev1.PodFailed
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: sandbox.BranchRestoreContainer,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Message: report}}}}
		if onCreate != nil {
			onCreate()
		}
		return false, p, nil
	})
	f.a.Kube = kube
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RestoreBranch, f.req)
	var out RestoreResult
	if err == nil {
		_ = v.Get(&out)
	}
	return out, err
}

// M15 (D179): after a member's revert merged, a git-only pod moves its agent
// branch onto the base branch with the change committed again; the head it
// reports is the provider's.
func TestRestoreBranch(t *testing.T) {
	f := newRestoreFixture(t)
	f.req.Method = domain.MergeRebase
	out, err := f.restore(t, 0, "restored "+restoredHead+" "+queuedBase, func() { f.prov.branches[f.run.Branch] = restoredHead })
	if err != nil || out.Outcome != RestoreDone || out.HeadSHA != restoredHead {
		t.Fatalf("restore = %+v, %v", out, err)
	}
	if len(f.pods) != 1 {
		t.Fatalf("pods = %d", len(f.pods))
	}
	env := map[string]string{}
	for _, e := range f.pods[0].Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["RESTORE_BRANCH"] != f.run.Branch || env["RESTORE_BASE"] != "main" || env["RESTORE_MERGE"] != mergedAt || env["RESTORE_BEFORE"] != queuedBase ||
		env["RESTORE_MESSAGE"] == "" || env["RESTORE_URL"] != "http://cp:8081/git/"+f.in.Repo+".git" {
		t.Errorf("pod env = %v", env)
	}
	grant := decodeGrant(t, f.a.Signer, env["GIT_CONFIG_VALUE_0"])
	if grant.ReadOnly || grant.IssueKey != f.in.IssueKey || grant.Repo != f.in.Repo {
		t.Errorf("grant = %+v: the pod may push only the issue's branches in this repository", grant)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(f.req.StepRunID))
	if step.Status != domain.ExecSucceeded || step.CommitSHA != restoredHead {
		t.Errorf("step = %s at %q", step.Status, step.CommitSHA)
	}
}

func TestRestoreBranchWhatIsNotRestored(t *testing.T) {
	tests := []struct {
		name   string
		exit   int32
		report string
		want   string
		step   domain.ExecStatus
	}{
		{"later changes conflict", sandbox.BranchRestoreExitConflict, "conflict " + queuedBase + " web/App.jsx", RestoreFailed, domain.ExecFailed},
		{"the merge is not in the history", sandbox.BranchRestoreExitMissing, "missing " + mergedAt, RestoreFailed, domain.ExecFailed},
		{"the base already holds the change", sandbox.BranchRestoreExitEmpty, "empty " + queuedBase, RestoreNothing, domain.ExecSucceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRestoreFixture(t)
			out, err := f.restore(t, tt.exit, tt.report, nil)
			if err != nil || out.Outcome != tt.want || out.Reason == "" {
				t.Fatalf("restore = %+v, %v", out, err)
			}
			if step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(f.req.StepRunID)); step.Status != tt.step {
				t.Errorf("step = %s, want %s", step.Status, tt.step)
			}
		})
	}
	t.Run("a rebase merge without the base it was made on", func(t *testing.T) {
		f := newRestoreFixture(t)
		f.req.Method, f.req.Member.BaseSHA = domain.MergeRebase, ""
		out, err := f.restore(t, 0, "", nil)
		if err != nil || out.Outcome != RestoreFailed || len(f.pods) != 0 {
			t.Fatalf("restore = %+v, %v, pods %d", out, err, len(f.pods))
		}
	})
}

// A pod that reports a head the provider does not have is not believed.
func TestRestoreBranchChecksTheReportedHead(t *testing.T) {
	f := newRestoreFixture(t)
	if _, err := f.restore(t, 0, "restored "+restoredHead+" "+queuedBase, nil); err == nil {
		t.Fatal("a head the provider lacks was trusted")
	}
}
