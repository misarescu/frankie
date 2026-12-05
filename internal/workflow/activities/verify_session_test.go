package activities

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/sandbox"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

const secretValue = "s3cret-Value-42"

// M20, D249: the session's credentials are the target's, opened as name ->
// value for the runner, and the browser returns screenshots only to a model
// that reads images.
func TestVerifySessionCarriesTheTargetsCredentials(t *testing.T) {
	f := newVerifyFx(t, nil)
	f.credential(t, "VERIFY_PASSWORD", secretValue)
	f.credential(t, "VERIFY_USER", "reader@example.com")
	s, err := f.prepare(f.input(f.newRun(t, "staging")), f.a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.a.verifySession(t.Context(), s.Run, config.APIAnthropic)
	if err != nil {
		t.Fatal(err)
	}
	if !got.GetBrowser() || !got.GetBrowserImages() || len(got.GetEnv()) != 2 || got.GetEnv()["VERIFY_PASSWORD"] != secretValue || got.GetEnv()["VERIFY_USER"] != "reader@example.com" {
		t.Errorf("session = %+v", got)
	}
	other, err := f.a.verifySession(t.Context(), s.Run, config.APIOpenAI)
	if err != nil || !other.GetBrowser() || other.GetBrowserImages() {
		t.Errorf("a model that does not read images: %+v, %v", other, err)
	}

	// A deployment without a credentials key cannot open them, and a retry does
	// not help.
	f.a.Secrets = nil
	if _, err := f.a.verifySession(t.Context(), s.Run, config.APIAnthropic); err == nil || !nonRetryable(err) {
		t.Errorf("no credentials key: %v", err)
	}
	// Nor one whose key was changed; the error names the credential, never its value.
	wrong, err := newVerifyFx(t, nil).box.Encrypt([]byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateVerifyCredential(t.Context(), store.NewVerifyCredential{ProjectID: f.projectID, Target: "staging", Name: "VERIFY_TOKEN", SealedSecret: wrong[:len(wrong)-1], By: "t"}); err != nil {
		t.Fatal(err)
	}
	f.a.Secrets = f.box
	if _, err := f.a.verifySession(t.Context(), s.Run, config.APIAnthropic); err == nil || !nonRetryable(err) || !strings.Contains(err.Error(), "VERIFY_TOKEN") || strings.Contains(err.Error(), secretValue) {
		t.Errorf("a credential that cannot be opened: %v", err)
	}
}

// M20, D249, invariant 1: the credentials are in the StartRequest only. Neither
// the session that the workflow carries (its input and history), nor the pod
// spec, nor the task of the agent holds a value.
func TestVerifyCredentialsStayOutOfThePodAndTheHistory(t *testing.T) {
	f := newVerifyFx(t, nil)
	f.credential(t, "VERIFY_PASSWORD", secretValue)
	s, err := f.prepare(f.input(f.newRun(t, "staging")), f.a)
	if err != nil {
		t.Fatal(err)
	}
	f.a.Agent.Namespace, f.a.Agent.RuntimeClass, f.a.Agent.ServiceAccount, f.a.Agent.PodDeadline = "frankie-agents", "kata", "frankie-agent", time.Hour
	f.a.Agent.EgressProxyURL, f.a.Agent.WorkspaceSize = "http://proxy:3128", resource.MustParse("1Gi")
	f.a.Agent.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("2Gi")}
	f.a.Agent.VerifierMemory, f.a.Agent.VerifierCPURequest = resource.MustParse("4Gi"), resource.MustParse("500m")
	s.Run.ToolchainImage = "localhost:30500/verifiers/misarescu/goodreads-clone@sha256:abc"
	pod, err := f.a.agentPodSpec(s.Issue, s.Run, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Labels[sandbox.RoleLabel] != sandbox.RoleVerifyAgent {
		t.Errorf("labels = %v, want role %s", pod.Labels, sandbox.RoleVerifyAgent)
	}
	c := pod.Spec.Containers[0]
	if c.Image != s.Run.ToolchainImage || c.Resources.Limits.Memory().String() != "4Gi" || c.Resources.Requests.Cpu().String() != "500m" {
		t.Errorf("image %q, limits %v, requests %v", c.Image, c.Resources.Limits, c.Resources.Requests)
	}
	for name, v := range map[string]any{"the session": s, "the pod": pod} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secretValue) {
			t.Errorf("%s holds a credential's value", name)
		}
	}
	if !strings.Contains(s.Issue.Spec, "VERIFY_PASSWORD") {
		t.Error("the task does not name the credential")
	}
	if strings.Contains(s.Issue.Spec, secretValue) {
		t.Error("the task holds a credential's value")
	}
}

// M20, D249: a Verify session is capped at what is left of the run's budget,
// and one with none left does not start.
func TestVerifySessionBudget(t *testing.T) {
	f := newVerifyFx(t, nil)
	s, err := f.prepare(f.input(f.newRun(t, "staging")), f.a)
	if err != nil {
		t.Fatal(err)
	}
	f.a.Agent.IssueBudgetUSD = 100
	set := f.a.sessionSettings(s.Run)
	if !set.verify || !set.readOnly {
		t.Fatalf("settings = %+v; a Verify session is a read-only one with a browser", set)
	}
	budget, exhausted, err := f.a.sessionBudget(t.Context(), s.Issue, s.Run, set)
	if err != nil || exhausted != "" || budget != 2 {
		t.Errorf("budget = %v, %q, %v; want the target's 2", budget, exhausted, err)
	}
	vid, _ := uuid.Parse(s.Run.VerifyRunID)
	if _, err := f.st.SetVerifyRunBudget(t.Context(), vid, 0.001); err != nil {
		t.Fatal(err)
	}
	if budget, exhausted, err := f.a.sessionBudget(t.Context(), s.Issue, s.Run, set); err != nil || budget != 0 || !strings.Contains(exhausted, "is used up") {
		t.Errorf("a run with nothing left: %v, %q, %v", budget, exhausted, err)
	}
	// A step that is not a Verify step of a run that is not Verify's gets no browser.
	plain := testRun
	plain.Step = &AgentStep{StepID: "implement", Verify: true}
	if f.a.sessionSettings(plain).verify {
		t.Error("a session of no Verify run is a Verify session")
	}
}

func TestBudgetSpent_M20(t *testing.T) {
	for name, tc := range map[string]struct {
		status      string
		spend, cap_ float64
		want        bool
	}{
		"no cap":                 {"succeeded", 5, 0, false},
		"succeeded under":        {"succeeded", 2.9, 3, false},
		"succeeded at the cap":   {"succeeded", 3, 3, true},
		"failed far under":       {"failed", 1, 3, false},
		"failed at 98 percent":   {"failed", 2.95, 3, true},
		"failed over":            {"failed", 3.4, 3, true},
		"aborted just under 98%": {"aborted", 2.9, 3, false},
	} {
		if got := budgetSpent(tc.status, tc.spend, tc.cap_); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// verifyEventRunner is a runner whose pod holds files and whose agent makes the
// given events, then ends.
type verifyEventRunner struct {
	*evidenceRunner
	events []*runnerv1.Event
}

func (r *verifyEventRunner) Events(_ *runnerv1.EventsRequest, s grpc.ServerStreamingServer[runnerv1.EventsResponse]) error {
	for _, e := range r.events {
		if err := s.Send(&runnerv1.EventsResponse{Event: e}); err != nil {
			return err
		}
	}
	return nil
}

func callEvent(seq int64, id, tool, args string) *runnerv1.Event {
	return &runnerv1.Event{Seq: seq, Time: timestamppb.Now(), Type: runnerv1.EventType_EVENT_TYPE_FACTORY_CALL, Payload: factoryEvent(id, tool, args)}
}

// M20, D249: the verify tools of a session's stream are answered through the
// runner, and the report the agent ends with is the session's result, which
// FileVerifyFindings turns into the run's outcome.
func TestRunAgentSessionAnswersVerifyToolCalls(t *testing.T) {
	f := newFilingFx(t)
	objects, err := objectstore.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.a.Objects = objects
	s, err := f.prepare(f.input(f.vr), f.a)
	if err != nil {
		t.Fatal(err)
	}
	f.tr.open = []domain.ExternalIssue{{Ref: "https://github.com/o/r/issues/4", Number: 4, Title: "Known", Body: verifyMarker("known-thing", "staging")}}
	f.a.Trackers = trackertest.Resolver{Tracker: f.tr}

	report := reportJSON(t, finding("cover-overlaps-title", "Cover overlaps the title"))
	rn := &verifyEventRunner{evidenceRunner: &evidenceRunner{files: map[string][]byte{"cover.png": pngBytes}}, events: []*runnerv1.Event{
		callEvent(1, "c1", "open_findings", `{}`),
		callEvent(2, "c2", "record_evidence", `{"path":"cover.png","kind":"screenshot","caption":"the overlap"}`),
		{Seq: 3, Time: timestamppb.Now(), Type: runnerv1.EventType_EVENT_TYPE_DONE, Payload: mustJSON(t, map[string]string{"status": "succeeded", "result": report})},
	}}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(srv, rn)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	f.a.RunnerAddr = func(AgentPod) string { return lis.Addr().String() }
	f.a.Agent.SessionTimeout = time.Hour
	env := activityEnv(f.a)
	env.SetHeartbeatDetails(sessionProgress{Started: true})

	val, err := env.ExecuteActivity(f.a.RunAgentSession, s.Issue, s.Run, AgentPod{Name: "p", IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	var res SessionResult
	if err := val.Get(&res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Result != report || res.BudgetUsed {
		t.Errorf("result = %+v", res)
	}
	rn.mu.Lock()
	defer rn.mu.Unlock()
	if len(rn.replies) != 2 {
		t.Fatalf("replies = %+v", rn.replies)
	}
	if r := rn.replies[0]; r.GetRequestId() != "c1" || r.GetError() != "" || !strings.Contains(r.GetResult(), "known-thing") {
		t.Errorf("open_findings was answered %+v", r)
	}
	if r := rn.replies[1]; r.GetRequestId() != "c2" || r.GetError() != "" || !strings.Contains(r.GetResult(), "evidence_id") {
		t.Errorf("record_evidence was answered %+v", r)
	}
	if all, err := f.st.ListVerifyEvidence(t.Context(), f.vr.ID); err != nil || len(all) != 1 || all[0].Caption != "the overlap" {
		t.Errorf("evidence = %+v, %v", all, err)
	}
}
