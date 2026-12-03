package activities

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/sandbox"
)

const updatedHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// finishUpdatePods ends every created update pod with the exit code and report.
func finishUpdatePods(kube *fake.Clientset, created *[]*corev1.Pod, exit int32, report string) {
	kube.PrependReactor("create", "pods", func(act k8stesting.Action) (bool, runtime.Object, error) {
		p := act.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		*created = append(*created, p.DeepCopy())
		p.Status.Phase = corev1.PodSucceeded
		if exit != 0 {
			p.Status.Phase = corev1.PodFailed
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: sandbox.BranchUpdateContainer,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Message: report}}}}
		return false, p, nil
	})
}

func (f *queueFixture) update(t *testing.T, exit int32, report string, method domain.MergeMethod) (BranchUpdateResult, string, []*corev1.Pod, error) {
	t.Helper()
	return f.updateFrom(t, exit, report, method, "")
}

func (f *queueFixture) updateFrom(t *testing.T, exit int32, report string, method domain.MergeMethod, from string) (BranchUpdateResult, string, []*corev1.Pod, error) {
	t.Helper()
	kube := fake.NewClientset()
	var created []*corev1.Pod
	finishUpdatePods(kube, &created, exit, report)
	f.a.Kube = kube
	id := f.step(t, "enqueue-update", domain.StepAction)
	v, err := activityEnv(f.a).ExecuteActivity(f.a.UpdateBranch, BranchUpdateRequest{Issue: f.in, RunID: f.run.RunID, StepRunID: id,
		StepID: "enqueue-update", Branch: f.run.Branch, HeadSHA: queuedHead, Method: method, From: from})
	var out BranchUpdateResult
	if err == nil {
		_ = v.Get(&out)
	}
	return out, id, created, err
}

// M6 (D87): the update pod pushes the issue's branch, and what it reports is
// checked against the provider.
func TestUpdateBranch(t *testing.T) {
	f := newQueueActivityFixture(t)
	f.prov.branches[f.run.Branch] = updatedHead // where the pod pushed
	f.a.Agent.NodeSelector = map[string]string{"k8s.scaleway.com/pool-name": "frankie-agents"}
	f.a.Agent.Tolerations = []corev1.Toleration{{Key: "frankie.dev/agents", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
	f.a.Agent.GuestMemoryHeadroom = resource.MustParse("512Mi")
	out, id, pods, err := f.update(t, 0, "updated "+updatedHead+" "+queuedBase, domain.MergeRebase)
	if err != nil || out.Outcome != BranchUpdated || out.HeadSHA != updatedHead || out.BaseSHA != queuedBase {
		t.Fatalf("update = %+v, %v", out, err)
	}
	step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(id))
	if step.Status != domain.ExecSucceeded || step.CommitSHA != updatedHead || step.PodName != pods[0].Name {
		t.Errorf("step = %s at %q in %q", step.Status, step.CommitSHA, step.PodName)
	}
	if pods[0].Spec.NodeSelector["k8s.scaleway.com/pool-name"] != "frankie-agents" { // D100
		t.Errorf("node selector = %v", pods[0].Spec.NodeSelector)
	}
	if len(pods[0].Spec.Tolerations) != 1 || pods[0].Spec.Tolerations[0].Key != "frankie.dev/agents" { // D101
		t.Errorf("tolerations = %v", pods[0].Spec.Tolerations)
	}
	if pods[0].Spec.Resources == nil || pods[0].Spec.Resources.Limits.Memory().Sign() <= 0 { // D103
		t.Errorf("pod resources = %v", pods[0].Spec.Resources)
	}
	c := pods[0].Spec.Containers[0]
	env := func(k string) string {
		for _, e := range c.Env {
			if e.Name == k {
				return e.Value
			}
		}
		return ""
	}
	if env("UPDATE_MODE") != "rebase" || env("UPDATE_HEAD") != queuedHead || env("UPDATE_BASE") != "main" ||
		env("GIT_COMMITTER_EMAIL") != "agent@frankie.invalid" || pods[0].Spec.Containers[0].Image != f.a.Agent.RunnerImage {
		t.Errorf("pod env %v image %s", c.Env, c.Image)
	}
	// The token may push, but only the issue's branches.
	grant := decodeGrant(t, f.a.Signer, env("GIT_CONFIG_VALUE_0"))
	if grant.ReadOnly || grant.IssueKey != f.in.IssueKey || grant.StepRunID != id {
		t.Errorf("grant = %+v", grant)
	}
}

// M7 (D122): the same update merges a side writer's branch into the issue's
// branch, instead of the base branch.
func TestUpdateBranchFrom(t *testing.T) {
	f := newQueueActivityFixture(t)
	f.prov.branches[f.run.Branch] = updatedHead
	side := f.run.Branch + "--e2e-tests"
	out, _, pods, err := f.updateFrom(t, 0, "updated "+updatedHead+" "+queuedBase, domain.MergeSquash, side)
	if err != nil || out.Outcome != BranchUpdated {
		t.Fatalf("update = %+v, %v", out, err)
	}
	var base, branch, mode string
	for _, e := range pods[0].Spec.Containers[0].Env {
		switch e.Name {
		case "UPDATE_BASE":
			base = e.Value
		case "UPDATE_BRANCH":
			branch = e.Value
		case "UPDATE_MODE":
			mode = e.Value
		}
	}
	if base != side || branch != f.run.Branch || mode != "merge" {
		t.Errorf("pod merges %q into %q (%s), want %q into %q (merge)", base, branch, mode, side, f.run.Branch)
	}
}

func TestUpdateBranchOutcomes(t *testing.T) {
	tests := []struct {
		name    string
		exit    int32
		report  string
		want    string
		status  domain.ExecStatus
		wantErr bool
	}{
		{"already up to date", 0, "uptodate " + queuedHead + " " + queuedBase, BranchUpToDate, domain.ExecSucceeded, false},
		{"conflict", 4, "conflict " + queuedBase + " web/App.jsx", BranchConflict, domain.ExecFailed, false},
		{"moved", 3, "moved " + updatedHead, BranchMoved, domain.ExecFailed, false},
		{"diverged (M16)", 5, "diverged " + queuedBase, BranchDiverged, domain.ExecFailed, false},
		// The pod claims a push the provider does not show.
		{"unverified push", 0, "updated " + updatedHead + " " + queuedBase, "", "", true},
		{"no report", 1, "", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newQueueActivityFixture(t)
			out, id, _, err := f.update(t, tt.exit, tt.report, domain.MergeSquash)
			if (err != nil) != tt.wantErr || out.Outcome != tt.want {
				t.Fatalf("update = %+v, %v", out, err)
			}
			if tt.wantErr {
				return
			}
			if step, _ := f.a.Store.GetStepRun(t.Context(), uuid.MustParse(id)); step.Status != tt.status {
				t.Errorf("step = %s, want %s", step.Status, tt.status)
			}
		})
	}
}

// M16: Start, Mode and Expect reach the pod, and HeadSHA stays the lease.
func TestUpdateBranchStartModes(t *testing.T) {
	start := "cccccccccccccccccccccccccccccccccccccccc"
	tests := []struct {
		name string
		req  BranchUpdateRequest
		want map[string]string
	}{
		{"merge from a start commit", BranchUpdateRequest{Start: start, From: "agent/gc-2/prev"},
			map[string]string{"UPDATE_START": start, "UPDATE_OP": "", "UPDATE_HEAD": queuedHead, "UPDATE_BASE": "agent/gc-2/prev"}},
		{"reset", BranchUpdateRequest{Start: start, Mode: BranchModeReset},
			map[string]string{"UPDATE_START": start, "UPDATE_OP": "reset", "UPDATE_HEAD": queuedHead}},
		{"sync", BranchUpdateRequest{Mode: BranchModeSync, Expect: start},
			map[string]string{"UPDATE_OP": "sync", "UPDATE_EXPECT": start, "UPDATE_START": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newQueueActivityFixture(t)
			f.prov.branches[f.run.Branch] = updatedHead
			kube := fake.NewClientset()
			var created []*corev1.Pod
			finishUpdatePods(kube, &created, 0, "updated "+updatedHead+" "+queuedBase)
			f.a.Kube = kube
			tt.req.Issue, tt.req.RunID, tt.req.StepRunID, tt.req.StepID = f.in, f.run.RunID, f.step(t, "enqueue-update", domain.StepAction), "enqueue-update"
			tt.req.Branch, tt.req.HeadSHA, tt.req.Method = f.run.Branch, queuedHead, domain.MergeSquash
			if _, err := activityEnv(f.a).ExecuteActivity(f.a.UpdateBranch, tt.req); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, e := range created[0].Spec.Containers[0].Env {
				got[e.Name] = e.Value
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// M16: bad Start, Mode and Expect are refused before a pod exists.
func TestUpdateBranchRejectsBadModes(t *testing.T) {
	sha := "cccccccccccccccccccccccccccccccccccccccc"
	for name, req := range map[string]BranchUpdateRequest{
		"unknown mode":        {Mode: "squash"},
		"sync without expect": {Mode: BranchModeSync},
		"reset without start": {Mode: BranchModeReset},
		"expect without sync": {Expect: sha},
		"short start":         {Start: "abc"},
		"short expect":        {Mode: BranchModeSync, Expect: "abc"},
	} {
		t.Run(name, func(t *testing.T) {
			if req.validate() == nil {
				t.Errorf("%+v accepted", req)
			}
		})
	}
	if err := (BranchUpdateRequest{Mode: BranchModeSync, Expect: sha, Start: sha}).validate(); err != nil {
		t.Errorf("valid request refused: %v", err)
	}
}

// decodeGrant reads the grant of the git proxy token in an extraHeader value.
func decodeGrant(t *testing.T, s *gitproxy.Signer, header string) gitproxy.Grant {
	t.Helper()
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, "Authorization: Basic "))
	g, err := s.Verify(strings.TrimPrefix(string(raw), "x-token:"))
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	return g
}
