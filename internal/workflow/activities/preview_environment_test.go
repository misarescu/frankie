package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/driverstest"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// statusProvider records the commit statuses set on it.
type statusProvider struct {
	connectors.Provider
	mu  sync.Mutex
	set []string
}

func (p *statusProvider) SetCommitStatus(_ context.Context, repo, sha, ctxName string, state domain.CheckState, desc, target string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.set = append(p.set, fmt.Sprintf("%s@%s %s %s %q %s", repo, sha[:1], ctxName, state, desc, target))
	return nil
}

type envFixture struct {
	a        *Activities
	driver   *driverstest.Fake
	prov     *statusProvider
	preview  domain.Preview
	input    PreviewEnvironmentInput
	verified []VerifyRequest
	verdict  Verification
}

func (f *envFixture) Verify(_ context.Context, req VerifyRequest) (Verification, error) {
	f.verified = append(f.verified, req)
	return f.verdict, nil
}

const (
	envWeb = "acme/web"
	envAPI = "acme/api"
)

func envSHA(n int) string { return fmt.Sprintf("%d%039d", n, 0) }

// newEnvFixture is a preview of acme/web#7 in the status deploying, with the
// api at its base head when multi.
func newEnvFixture(t *testing.T, multi bool) *envFixture {
	t.Helper()
	st := storetest.New(t)
	project, err := st.CreateProject(t.Context(), "acme", "ac")
	if err != nil {
		t.Fatal(err)
	}
	f := &envFixture{prov: &statusProvider{}, verdict: Verification{Passed: true, Summary: "12 tests passed"},
		driver: &driverstest.Fake{DriverName: "flux-preview", Caps: drivers.Capabilities{Preview: true, Rollback: true, Health: true}}}
	reg, err := drivers.NewRegistry(f.driver)
	if err != nil {
		t.Fatal(err)
	}
	f.a = &Activities{Store: st, Drivers: reg, Verifier: f, GitHub: f.prov, Log: quietLog(),
		Release: ReleaseConfig{PollInterval: time.Millisecond, PreviewTimeout: 50 * time.Millisecond}}
	desired := []domain.PreviewHead{{Repo: envWeb, Number: 7, SHA: envSHA(1), Role: domain.PreviewRoleEntry, Branch: "feature/7"}}
	if multi {
		desired = append(desired, domain.PreviewHead{Repo: envAPI, SHA: envSHA(2), Role: domain.PreviewRoleDeployed, Base: true, Branch: "main"})
	}
	p, err := st.UpsertPreviewDesired(t.Context(), store.PreviewDesired{ProjectID: project.ID, Key: "ac-7", AnchorRepo: envWeb, AnchorNumber: 7, Desired: desired,
		Entries: []domain.PreviewEntry{{Name: "app", Repo: envWeb, Host: "ac-7.xmischu.org", Upstream: "http://web.example/pr-7"}}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if f.preview, err = st.TransitionPreview(t.Context(), p.ID, domain.PreviewQueued, domain.PreviewDeploying, store.PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	f.input = PreviewEnvironmentInput{PreviewID: p.ID.String(), Op: PreviewOpDeploy, Primary: envWeb, BaseBranch: "main",
		Stage: config.Stage{Name: "preview", Driver: "flux-preview", Config: json.RawMessage(`{}`), URL: "http://web.example/pr-{changeRequest}",
			Verify:  config.StageVerify{Suite: config.SuiteE2E},
			Preview: &config.StagePreview{Seed: "preview:seed"}}}
	return f
}

func (f *envFixture) get(t *testing.T) domain.Preview {
	t.Helper()
	p, err := f.a.Store.GetPreview(t.Context(), f.preview.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// M20.1 (D262): a deployment publishes the desired heads as the preview's
// deployment, keeps the driver's state in the row at once and marks the change
// request's head pending; the base head of an untouched repository gets no
// status.
func TestDeployPreviewEnvironment(t *testing.T) {
	f := newEnvFixture(t, false)
	dep, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input)
	if err != nil || dep.NoRoom != "" || dep.Skipped != "" || len(dep.State) == 0 || len(dep.Heads) != 1 {
		t.Fatalf("DeployPreviewEnvironment = %+v, %v", dep, err)
	}
	call := f.driver.Calls()[0]
	s := call.Request.Subject
	if call.Op != driverstest.OpPublish || call.Request.Deployment.ID != f.preview.ID || s.Repo != envWeb || s.SHA != envSHA(1) || s.ChangeRequest != 7 || len(s.Commits) != 0 {
		t.Errorf("publish = %+v", call)
	}
	// M20.1 (D262): the row keeps the stage that published it with the state.
	stage, state := unwrapPreviewDriverState(f.get(t).DriverState)
	if stage == nil || stage.Driver != "flux-preview" || stage.Name != "preview" || canonJSON(state) != canonJSON(dep.State) {
		t.Errorf("driver state in the row = %s (stage %v, state %s)", f.get(t).DriverState, stage, state)
	}
	if len(f.prov.set) != 1 || !strings.HasPrefix(f.prov.set[0], envWeb+"@1 frankie/preview pending") {
		t.Errorf("statuses = %v", f.prov.set)
	}
}

// M20.1 (D262): a published preview names itself to the driver: its key and the
// public host of each entry that has one (an ingress is rendered from them).
func TestDeployPreviewEnvironmentCarriesKeyAndHosts(t *testing.T) {
	f := newEnvFixture(t, true)
	if _, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input); err != nil {
		t.Fatal(err)
	}
	s := f.driver.Calls()[0].Request.Subject
	if s.PreviewKey != "ac-7" || len(s.Hosts) != 1 || s.Hosts["app"] != "ac-7.xmischu.org" {
		t.Errorf("subject = %+v", s)
	}
}

// M20.1 (D262): a Publish that fails records nothing as deployed and no driver
// state, so the preview is tried again, and the error carries the heads it was
// for (the commit statuses name them).
func TestDeployPreviewEnvironmentFailedPublishRecordsNothing(t *testing.T) {
	f := newEnvFixture(t, false)
	f.driver.Errs = map[string]error{driverstest.OpPublish: fmt.Errorf("git is down")}
	_, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input)
	tried := TriedHeadsOf(err)
	if err == nil || !domain.PreviewHeadsEqual(tried, f.preview.Desired) {
		t.Fatalf("err = %v, tried %v", err, tried)
	}
	res := PreviewEnvironmentResult{PreviewEnvironmentCall: PreviewEnvironmentCall{PreviewEnvironmentInput: f.input}, Outcome: PreviewDeployFailed, Reason: "publishing it failed", Tried: tried}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, res); err != nil {
		t.Fatal(err)
	}
	got := f.get(t)
	if got.Status != domain.PreviewFailed || len(got.Deployed) != 0 || !got.NeedsDeploy() || !emptyDriverState(got.DriverState) {
		t.Errorf("preview = %+v", got)
	}
	if last := f.prov.set[len(f.prov.set)-1]; !strings.Contains(last, envWeb+"@1 frankie/preview failure") {
		t.Errorf("statuses = %v", f.prov.set)
	}
}

// M20.1 (D262): a preview that waits for the same reason again repeats neither
// the pending status at the start of its deployment nor when it queues again.
func TestDeployPreviewEnvironmentNoRoomAgainKeepsStatus(t *testing.T) {
	f := newEnvFixture(t, false)
	f.driver.Errs = map[string]error{driverstest.OpPublish: fmt.Errorf("%w: 2 of 2 slots", drivers.ErrNoRoom)}
	for round := range 3 {
		dep, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input)
		if err != nil || dep.NoRoom == "" {
			t.Fatalf("round %d: %+v, %v", round, dep, err)
		}
		call := PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: dep.Heads}
		if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, PreviewEnvironmentResult{PreviewEnvironmentCall: call, Outcome: PreviewDeployQueued, Reason: dep.NoRoom}); err != nil {
			t.Fatal(err)
		}
		// The reconciler admits it again, keeping the reason it waited.
		if _, err := f.a.Store.TransitionPreview(t.Context(), f.preview.ID, domain.PreviewQueued, domain.PreviewDeploying, store.PreviewUpdate{Error: f.get(t).Error}); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.prov.set) != 2 {
		t.Errorf("statuses = %v, want the deploying one and the waiting one, once", f.prov.set)
	}
}

// A stage with no room puts the preview back in the queue, which keeps the place
// it first took in it.
func TestDeployPreviewEnvironmentWithoutRoom(t *testing.T) {
	f := newEnvFixture(t, false)
	f.driver.Errs = map[string]error{driverstest.OpPublish: fmt.Errorf("%w: 2 of 2 slots", drivers.ErrNoRoom)}
	dep, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input)
	if err != nil || !strings.Contains(dep.NoRoom, "no room for a preview on preview") || len(dep.State) != 0 {
		t.Fatalf("DeployPreviewEnvironment = %+v, %v", dep, err)
	}
	queuedAt := f.preview.QueuedAt
	call := PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: dep.Heads}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, PreviewEnvironmentResult{PreviewEnvironmentCall: call, Outcome: PreviewDeployQueued, Reason: dep.NoRoom}); err != nil {
		t.Fatal(err)
	}
	got := f.get(t)
	if got.Status != domain.PreviewQueued || got.QueuedAt == nil || !got.QueuedAt.Equal(*queuedAt) || !strings.Contains(got.Error, "no room") || len(got.Deployed) != 0 {
		t.Errorf("preview = %+v", got)
	}
	if last := f.prov.set[len(f.prov.set)-1]; !strings.Contains(last, "pending") || !strings.Contains(last, "Waiting for room") {
		t.Errorf("status = %q", last)
	}
}

// A driver that fails is an error to retry, a preview no longer being deployed
// is skipped, and a driver error that is final is not retried.
func TestDeployPreviewEnvironmentErrors(t *testing.T) {
	f := newEnvFixture(t, false)
	f.driver.Errs = map[string]error{driverstest.OpPublish: fmt.Errorf("git is down")}
	if _, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input); err == nil || !strings.Contains(err.Error(), "git is down") {
		t.Errorf("err = %v", err)
	}
	f.driver.Errs = nil
	if _, err := f.a.Store.TransitionPreview(t.Context(), f.preview.ID, domain.PreviewDeploying, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedEvicted}); err != nil {
		t.Fatal(err)
	}
	dep, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, f.input)
	if err != nil || !strings.Contains(dep.Skipped, "removing") {
		t.Errorf("a preview being removed: %+v, %v", dep, err)
	}
	bad := f.input
	bad.PreviewID = uuid.NewString()
	if _, err := execute[PreviewEnvironmentDeployed](t, f.a, f.a.DeployPreviewEnvironment, bad); err == nil {
		t.Error("a preview that does not exist was deployed")
	}
}

// For several repositories the driver gets every deployed commit, the anchor's
// first as the subject; a preview with no head for its anchor is an error.
func TestPreviewRequestCarriesEveryDeployedCommit(t *testing.T) {
	f := newEnvFixture(t, true)
	req, err := previewRequest(f.preview, f.input.Stage, f.preview.Desired, nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.Subject.Repo != envWeb || req.Subject.SHA != envSHA(1) || req.Subject.ChangeRequest != 7 || req.Deployment.ID != f.preview.ID ||
		!slices.Equal(req.Subject.Commits, []drivers.Commit{{Repo: envAPI, SHA: envSHA(2)}, {Repo: envWeb, SHA: envSHA(1)}}) {
		t.Errorf("request = %+v", req)
	}
	if _, err := previewRequest(f.preview, f.input.Stage, f.preview.Desired[:1], nil); err == nil {
		t.Error("a preview whose anchor has no head was accepted")
	}
}

// The deployment is awaited with the heads that were published, not the ones the
// row wants by now.
func TestAwaitPreviewEnvironment(t *testing.T) {
	f := newEnvFixture(t, false)
	call := PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: f.preview.Desired, State: json.RawMessage(`{"sha":"x"}`)}
	st, err := execute[StageStatus](t, f.a, f.a.AwaitPreviewEnvironment, call)
	if err != nil || !st.Ready {
		t.Fatalf("AwaitPreviewEnvironment = %+v, %v", st, err)
	}
	if c := f.driver.Calls()[0]; c.Op != driverstest.OpStatus || c.Request.Subject.SHA != envSHA(1) || string(c.Request.Deployment.State) != `{"sha":"x"}` {
		t.Errorf("status call = %+v", c)
	}
	f.driver.Phase, f.driver.Message = drivers.PhaseFailed, "image not found"
	if st, err := execute[StageStatus](t, f.a, f.a.AwaitPreviewEnvironment, call); err != nil || st.Ready || !strings.Contains(st.Reason, "image not found") {
		t.Errorf("a failed deployment: %+v, %v", st, err)
	}
}

// The seed suite runs from the primary's commit on the change request's branch
// against the entry point's internal URL, which PREVIEW_URL names; the stage's
// verification is the other suite, in its own pod.
func TestRunPreviewEnvironmentSuite(t *testing.T) {
	f := newEnvFixture(t, true)
	call := PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: f.preview.Desired}
	seed, err := execute[Verification](t, f.a, f.a.RunPreviewEnvironmentSuite, PreviewSuiteRequest{PreviewEnvironmentCall: call, Kind: PreviewSuiteSeed})
	if err != nil || !seed.Passed {
		t.Fatalf("seed = %+v, %v", seed, err)
	}
	verify, err := execute[Verification](t, f.a, f.a.RunPreviewEnvironmentSuite, PreviewSuiteRequest{PreviewEnvironmentCall: call, Kind: PreviewSuiteVerify})
	if err != nil || !verify.Passed || len(f.verified) != 2 {
		t.Fatalf("verify = %+v, %v (%d runs)", verify, err, len(f.verified))
	}
	s, v := f.verified[0], f.verified[1]
	if s.Kind != config.VerifyNamedSuite || s.Suite != "preview:seed" || s.Repo != envWeb || s.SHA != envSHA(1) || s.Branch != "feature/7" || s.BaseBranch != "main" ||
		s.URL != "http://web.example/pr-7" || s.Env["PREVIEW_URL"] != "http://web.example/pr-7" || s.Env["PREVIEW_PUBLIC_URL"] != "https://ac-7.xmischu.org" ||
		s.Env["PREVIEW_KEY"] != "ac-7" || s.RunID != f.preview.ID.String() || s.IssueKey != "preview-ac-7" || s.ReleaseID != "" {
		t.Errorf("seed request = %+v", s)
	}
	if v.Kind != config.VerifyE2ESuite || v.DeploymentID == s.DeploymentID {
		t.Errorf("verify request = %+v", v)
	}
	if _, err := uuid.Parse(s.DeploymentID); err != nil {
		t.Errorf("deployment id %q: %v", s.DeploymentID, err)
	}
	// Another head is another run of the same suite.
	call.Heads = []domain.PreviewHead{{Repo: envWeb, Number: 7, SHA: envSHA(3), Role: domain.PreviewRoleEntry, Branch: "feature/7"}}
	if _, err := execute[Verification](t, f.a, f.a.RunPreviewEnvironmentSuite, PreviewSuiteRequest{PreviewEnvironmentCall: call, Kind: PreviewSuiteSeed}); err != nil {
		t.Fatal(err)
	}
	if f.verified[2].DeploymentID == s.DeploymentID {
		t.Error("a new head adopted the previous head's pod")
	}
}

// The preview is ready with what it runs and the driver's state, each change
// request head gets a success linking to the preview, and a retry of the
// finished Activity or a preview a person removed meanwhile is left alone.
func TestFinishPreviewEnvironmentReady(t *testing.T) {
	f := newEnvFixture(t, true)
	state := json.RawMessage(`{"sha":"x"}`)
	if _, err := f.a.Store.SetPreviewDriverState(t.Context(), f.preview.ID, state); err != nil {
		t.Fatal(err)
	}
	res := PreviewEnvironmentResult{PreviewEnvironmentCall: PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: f.preview.Desired, State: state},
		Outcome: PreviewDeployReady, Summary: "12 tests passed"}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, res); err != nil {
		t.Fatal(err)
	}
	got := f.get(t)
	if got.Status != domain.PreviewReady || !domain.PreviewHeadsEqual(got.Deployed, got.Desired) || got.NeedsDeploy() || string(got.DriverState) != `{"sha": "x"}` || got.Error != "" {
		t.Errorf("preview = %+v", got)
	}
	if len(f.prov.set) != 1 || f.prov.set[0] != fmt.Sprintf(`%s@1 frankie/preview success "Preview ready: 12 tests passed" https://ac-7.xmischu.org`, envWeb) {
		t.Errorf("statuses = %v", f.prov.set)
	}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, res); err != nil || len(f.prov.set) != 1 {
		t.Errorf("a retry: %v, statuses %v", err, f.prov.set)
	}
}

// A deployment that failed after its heads were published keeps them as
// deployed, so that only a new head deploys again, and says why on the head.
func TestFinishPreviewEnvironmentFailed(t *testing.T) {
	f := newEnvFixture(t, false)
	res := PreviewEnvironmentResult{PreviewEnvironmentCall: PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: f.preview.Desired}, Outcome: PreviewDeployFailed, Reason: strings.Repeat("seeding it failed ", 20)}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, res); err != nil {
		t.Fatal(err)
	}
	got := f.get(t)
	if got.Status != domain.PreviewFailed || got.NeedsDeploy() || got.Error != res.Reason {
		t.Errorf("preview = %+v", got)
	}
	if len(f.prov.set) != 1 || !strings.Contains(f.prov.set[0], "frankie/preview failure") || len(strings.Split(f.prov.set[0], `"`)[1]) > 140 {
		t.Errorf("statuses = %v", f.prov.set)
	}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, PreviewEnvironmentResult{PreviewEnvironmentCall: res.PreviewEnvironmentCall, Outcome: "weird"}); err == nil {
		t.Error("an unknown outcome was accepted")
	}
}

// A person's removal during a deployment wins: finishing it changes nothing.
func TestFinishPreviewEnvironmentAfterRemoval(t *testing.T) {
	f := newEnvFixture(t, false)
	if _, err := f.a.Store.TransitionPreview(t.Context(), f.preview.ID, domain.PreviewDeploying, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedEvicted}); err != nil {
		t.Fatal(err)
	}
	res := PreviewEnvironmentResult{PreviewEnvironmentCall: PreviewEnvironmentCall{PreviewEnvironmentInput: f.input, Heads: f.preview.Desired}, Outcome: PreviewDeployReady}
	if _, err := execute[struct{}](t, f.a, f.a.FinishPreviewEnvironment, res); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t); got.Status != domain.PreviewRemoving || len(f.prov.set) != 0 {
		t.Errorf("preview = %s, statuses %v", got.Status, f.prov.set)
	}
}

// A removal rolls the deployment back with the state the row keeps and marks the
// preview removed; one that never reached the driver is not rolled back.
func TestRemovePreviewEnvironment(t *testing.T) {
	f := newEnvFixture(t, false)
	if _, err := f.a.Store.SetPreviewDriverState(t.Context(), f.preview.ID, json.RawMessage(`{"commit":"c1"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionPreview(t.Context(), f.preview.ID, domain.PreviewDeploying, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedMerged}); err != nil {
		t.Fatal(err)
	}
	in := f.input
	in.Op = PreviewOpRemove
	if _, err := execute[struct{}](t, f.a, f.a.RemovePreviewEnvironment, in); err != nil {
		t.Fatal(err)
	}
	calls := f.driver.Calls()
	if len(calls) != 1 || calls[0].Op != driverstest.OpRollback || string(calls[0].Request.Deployment.State) != `{"commit": "c1"}` || calls[0].Request.Subject.SHA != envSHA(1) {
		t.Errorf("calls = %+v", calls)
	}
	if got := f.get(t); got.Status != domain.PreviewRemoved || got.RemoveReason != domain.PreviewRemovedMerged || got.RemovedAt == nil {
		t.Errorf("preview = %+v", got)
	}
	// Again: nothing left to do.
	if _, err := execute[struct{}](t, f.a, f.a.RemovePreviewEnvironment, in); err != nil || len(f.driver.Calls()) != 1 {
		t.Errorf("a second removal: %v, %d calls", err, len(f.driver.Calls()))
	}

	g := newEnvFixture(t, false)
	if _, err := g.a.Store.TransitionPreview(t.Context(), g.preview.ID, domain.PreviewDeploying, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedTTL}); err != nil {
		t.Fatal(err)
	}
	if _, err := execute[struct{}](t, g.a, g.a.RemovePreviewEnvironment, g.input); err != nil || len(g.driver.Calls()) != 0 || g.get(t).Status != domain.PreviewRemoved {
		t.Errorf("a preview that never reached the driver: %v, %d calls, %s", err, len(g.driver.Calls()), g.get(t).Status)
	}
}

// A driver that cannot roll back keeps the preview removing, for a retry.
func TestRemovePreviewEnvironmentRollbackFails(t *testing.T) {
	f := newEnvFixture(t, false)
	if _, err := f.a.Store.SetPreviewDriverState(t.Context(), f.preview.ID, json.RawMessage(`{"commit":"c1"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionPreview(t.Context(), f.preview.ID, domain.PreviewDeploying, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedClosed}); err != nil {
		t.Fatal(err)
	}
	f.driver.Errs = map[string]error{driverstest.OpRollback: fmt.Errorf("git is down")}
	if _, err := execute[struct{}](t, f.a, f.a.RemovePreviewEnvironment, f.input); err == nil {
		t.Fatal("a failed rollback was not reported")
	}
	if got := f.get(t); got.Status != domain.PreviewRemoving {
		t.Errorf("preview = %s", got.Status)
	}
}

// M20.1 (D262): a removal rolls back with the stage stored with the driver's
// state, not the one the workflow was started with, so it does not depend on
// the project's configuration being readable then.
func TestRemovePreviewEnvironmentUsesStoredStage(t *testing.T) {
	f := newEnvFixture(t, false)
	record, err := wrapPreviewDriverState(f.input.Stage, []byte(`{"commit":"c1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.SetPreviewDriverState(t.Context(), f.preview.ID, record); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Store.TransitionPreview(t.Context(), f.preview.ID, domain.PreviewDeploying, domain.PreviewRemoving, store.PreviewUpdate{RemoveReason: domain.PreviewRemovedClosed}); err != nil {
		t.Fatal(err)
	}
	in := f.input
	in.Op, in.Stage = PreviewOpRemove, config.Stage{} // the project has no preview stage any more
	if _, err := execute[struct{}](t, f.a, f.a.RemovePreviewEnvironment, in); err != nil {
		t.Fatal(err)
	}
	calls := f.driver.Calls()
	if len(calls) != 1 || calls[0].Op != driverstest.OpRollback || calls[0].Request.Stage.Name != "preview" || canonJSON(calls[0].Request.Deployment.State) != `{"commit":"c1"}` {
		t.Errorf("calls = %+v", calls)
	}
	if got := f.get(t); got.Status != domain.PreviewRemoved {
		t.Errorf("preview = %s", got.Status)
	}
}

// canonJSON is raw JSON without the spacing Postgres gives jsonb.
func canonJSON(raw []byte) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	out, _ := json.Marshal(v)
	return string(out)
}
