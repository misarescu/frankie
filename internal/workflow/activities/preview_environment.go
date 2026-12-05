package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/store"
)

// What the PreviewEnvironment workflow does to a preview environment (M20.1,
// D219, D262). The preview's row in Postgres is its state (invariant 8): the
// workflow input names the preview and carries the stage's configuration as the
// reconciler read it from the base branch (invariant 4); every Activity reads
// the rest from the row, and the heads a deployment is for travel with it.

// Operations of the PreviewEnvironment workflow.
const (
	PreviewOpDeploy = "deploy"
	PreviewOpRemove = "remove"
)

// Outcomes of a deployment, for FinishPreviewEnvironment.
const (
	PreviewDeployReady  = "ready"
	PreviewDeployFailed = "failed"
	PreviewDeployQueued = "queued"
)

// Suite kinds RunPreviewEnvironmentSuite runs.
const (
	PreviewSuiteSeed   = "seed"
	PreviewSuiteVerify = "verify"
)

// PreviewEnvironmentInput starts the PreviewEnvironment workflow.
type PreviewEnvironmentInput struct {
	PreviewID string
	Op        string
	// Stage is the project's preview stage, read from the primary repository's
	// base branch when the workflow starts.
	Stage config.Stage
	// Primary and BaseBranch are the project's primary repository, whose
	// configuration declares the suites.
	Primary    string
	BaseBranch string
}

// PreviewEnvironmentWorkflowID is the ID of a preview's deploy workflow: one at
// a time per preview, and a later one when it finished.
func PreviewEnvironmentWorkflowID(previewID string) string { return "preview-env/" + previewID }

// PreviewEnvironmentRemoveWorkflowID is the ID of a preview's remove workflow,
// apart from the deploy's so that a person's removal can cancel a deployment and
// then take over.
func PreviewEnvironmentRemoveWorkflowID(previewID string) string {
	return "preview-env/" + previewID + "/remove"
}

// PreviewEnvironmentDeployed is what DeployPreviewEnvironment did: the heads it
// published and the driver's state, or why the stage had no room.
type PreviewEnvironmentDeployed struct {
	Heads  []domain.PreviewHead
	State  json.RawMessage `json:",omitempty"`
	NoRoom string          `json:",omitempty"`
	// Skipped says the preview is no longer one to deploy (it is being removed,
	// say): the workflow ends without touching it.
	Skipped string `json:",omitempty"`
}

// PreviewEnvironmentCall is a deployment's later calls: the input, the heads
// that were published and the state the driver returned.
type PreviewEnvironmentCall struct {
	PreviewEnvironmentInput
	Heads []domain.PreviewHead
	State json.RawMessage `json:",omitempty"`
}

// PreviewSuiteRequest runs the seed or the verification suite of a deployment.
type PreviewSuiteRequest struct {
	PreviewEnvironmentCall
	Kind string // PreviewSuiteSeed or PreviewSuiteVerify
}

// PreviewEnvironmentResult ends a deployment: what it came to, and for the
// commit status why. Heads are the heads that were published, which is what the
// preview records as deployed: none when the driver never took them.
type PreviewEnvironmentResult struct {
	PreviewEnvironmentCall
	Outcome string // PreviewDeployReady, PreviewDeployFailed or PreviewDeployQueued
	// Tried are the heads a deployment that failed to publish was for, for the
	// commit statuses only.
	Tried []domain.PreviewHead `json:",omitempty"`
	// Reason is why it failed or why it waits; Summary what the advisory
	// verification found, for a preview that is ready.
	Reason  string `json:",omitempty"`
	Summary string `json:",omitempty"`
}

// previewOf returns the preview a deployment is for, or why it is not
// one any more.
func (a *Activities) previewOf(ctx context.Context, id string) (domain.Preview, error) {
	pid, err := uuid.Parse(id)
	if err != nil {
		return domain.Preview{}, temporal.NewNonRetryableApplicationError("bad preview id", "input", err)
	}
	p, err := a.Store.GetPreview(ctx, pid)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Preview{}, temporal.NewNonRetryableApplicationError("preview "+id+" does not exist", "input", err)
	}
	return p, err
}

// previewAnchor returns the head of the preview's anchor change request.
func previewAnchor(p domain.Preview, heads []domain.PreviewHead) (domain.PreviewHead, bool) {
	for _, h := range heads {
		if h.Repo == p.AnchorRepo && h.Number == p.AnchorNumber {
			return h, true
		}
	}
	return domain.PreviewHead{}, false
}

// previewDriverRecord is what a preview's row keeps of its driver: the driver's
// own state and the stage that published it, so that taking the preview down
// does not depend on the project's configuration being readable then (M20.1,
// D262). A row without the stage (an older one) keeps the driver's state as it
// is.
type previewDriverRecord struct {
	Stage *config.Stage   `json:"stage,omitempty"`
	State json.RawMessage `json:"state"`
}

func wrapPreviewDriverState(stage config.Stage, state []byte) (json.RawMessage, error) {
	return json.Marshal(previewDriverRecord{Stage: &stage, State: json.RawMessage(state)})
}

// unwrapPreviewDriverState returns the stage stored with a preview's driver
// state, if any, and the driver's state.
func unwrapPreviewDriverState(raw json.RawMessage) (*config.Stage, json.RawMessage) {
	var rec previewDriverRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Stage == nil {
		return nil, raw
	}
	return rec.Stage, rec.State
}

// previewRequest is what the stage's driver gets for a preview whose heads are
// heads: the anchor change request's commit and, for more than one repository,
// every deployed commit.
func previewRequest(p domain.Preview, stage config.Stage, heads []domain.PreviewHead, state json.RawMessage) (drivers.Request, error) {
	anchor, ok := previewAnchor(p, heads)
	if !ok {
		return drivers.Request{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("preview %s has no head for its change request %s#%d", p.Key, p.AnchorRepo, p.AnchorNumber), "input", nil)
	}
	subject := drivers.Subject{Repo: anchor.Repo, SHA: anchor.SHA, ChangeRequest: p.AnchorNumber, PreviewKey: p.Key}
	for _, e := range p.Entries {
		if e.Host != "" {
			if subject.Hosts == nil {
				subject.Hosts = map[string]string{}
			}
			subject.Hosts[e.Name] = e.Host
		}
	}
	if len(heads) > 1 {
		for _, h := range heads {
			subject.Commits = append(subject.Commits, drivers.Commit{Repo: h.Repo, SHA: h.SHA})
		}
	}
	if len(state) == 0 {
		state = drivers.EmptyState
	}
	return drivers.Request{
		Stage:      drivers.Stage{Name: stage.Name, Config: stage.Config},
		Subject:    subject,
		Deployment: drivers.Deployment{ID: p.ID, State: state},
	}, nil
}

func (a *Activities) previewDriver(stage config.Stage) (drivers.Driver, error) {
	d, err := a.driverRegistry().Get(stage.Driver)
	if err != nil {
		return nil, temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	return d, nil
}

// previewURL is the address people open the preview at, empty without a public
// host.
func previewURL(p domain.Preview) string {
	for _, e := range p.Entries {
		if u := e.URL(); u != "" {
			return u
		}
	}
	return ""
}

// setPreviewStates sets the frankie/preview commit status of each change
// request head of a preview. A status that cannot be set is logged: it does
// not change the preview, which shows in Frankie either way.
func (a *Activities) setPreviewStates(ctx context.Context, heads []domain.PreviewHead, state domain.CheckState, description, target string) {
	if a.GitHub == nil {
		return
	}
	for _, h := range heads {
		if h.Base || h.Number == 0 {
			continue
		}
		err := a.GitHub.SetCommitStatus(ctx, h.Repo, h.SHA, domain.PreviewStatusContext, state, description, target)
		if err != nil && !errors.Is(err, domain.ErrProviderUnsupported) {
			a.Log.Warn("set the commit status of a preview", "repo", h.Repo, "sha", h.SHA, "error", err)
		}
	}
}

// noRoomPrefix starts the reason a preview waits for room, which the row keeps
// until a deployment ends, so that a preview that tries again does not repeat
// its commit status.
const noRoomPrefix = "no room for a preview on "

// publishFailed is a failed Publish: the heads it was for travel with the error
// (for the commit statuses; none of them was deployed).
func publishFailed(err error, heads []domain.PreviewHead) error {
	var app *temporal.ApplicationError
	if errors.As(err, &app) && app.NonRetryable() {
		return temporal.NewNonRetryableApplicationError(app.Message(), app.Type(), err, heads)
	}
	return temporal.NewApplicationErrorWithCause(err.Error(), "driver", err, heads)
}

// TriedHeadsOf returns the heads a failed DeployPreviewEnvironment was for.
func TriedHeadsOf(err error) []domain.PreviewHead {
	var app *temporal.ApplicationError
	var heads []domain.PreviewHead
	if errors.As(err, &app) && app.HasDetails() && app.Details(&heads) == nil {
		return heads
	}
	return nil
}

// DeployPreviewEnvironment publishes the heads the preview should run to the
// stage's driver, which replaces what it runs in place when it runs an older
// head, and keeps the driver's state, with the stage that published it, in the
// preview's row. A stage with no room is reported, not retried: the preview goes
// back to the queue. A retry publishes again, which drivers take as the same
// change. A Publish that fails records nothing as deployed.
func (a *Activities) DeployPreviewEnvironment(ctx context.Context, in PreviewEnvironmentInput) (PreviewEnvironmentDeployed, error) {
	p, err := a.previewOf(ctx, in.PreviewID)
	if err != nil {
		return PreviewEnvironmentDeployed{}, err
	}
	if p.Status != domain.PreviewDeploying {
		return PreviewEnvironmentDeployed{Skipped: "the preview is " + string(p.Status)}, nil
	}
	d, err := a.previewDriver(in.Stage)
	if err != nil {
		return PreviewEnvironmentDeployed{}, err
	}
	heads := p.Desired
	req, err := previewRequest(p, in.Stage, heads, nil)
	if err != nil {
		return PreviewEnvironmentDeployed{}, err
	}
	if !strings.HasPrefix(p.Error, noRoomPrefix) {
		a.setPreviewStates(ctx, heads, domain.CheckPending, "Frankie is deploying this change request's preview", "")
	}
	state, err := d.Publish(ctx, req)
	switch {
	case errors.Is(err, drivers.ErrNoRoom):
		return PreviewEnvironmentDeployed{Heads: heads, NoRoom: fmt.Sprintf("%s%s: %s", noRoomPrefix, in.Stage.Name, err)}, nil
	case err != nil:
		return PreviewEnvironmentDeployed{}, publishFailed(driverError("preview on "+in.Stage.Name, err), heads)
	}
	record, err := wrapPreviewDriverState(in.Stage, state)
	if err != nil {
		return PreviewEnvironmentDeployed{}, err
	}
	if _, err := a.Store.SetPreviewDriverState(ctx, p.ID, record); err != nil && !errors.Is(err, store.ErrConflict) {
		return PreviewEnvironmentDeployed{}, err
	}
	return PreviewEnvironmentDeployed{Heads: heads, State: json.RawMessage(state)}, nil
}

// AwaitPreviewEnvironment waits until the preview runs the heads it was given,
// its driver reports it failed, or the stage's readyTimeout passes.
func (a *Activities) AwaitPreviewEnvironment(ctx context.Context, call PreviewEnvironmentCall) (StageStatus, error) {
	p, err := a.previewOf(ctx, call.PreviewID)
	if err != nil {
		return StageStatus{}, err
	}
	d, err := a.previewDriver(call.Stage)
	if err != nil {
		return StageStatus{}, err
	}
	req, err := previewRequest(p, call.Stage, call.Heads, call.State)
	if err != nil {
		return StageStatus{}, err
	}
	return a.awaitDriver(ctx, d, req, call.Stage.Name, req.Subject.SHA, cmp.Or(call.Stage.ReadyWithin(), a.Release.previewTimeout()))
}

// RunPreviewEnvironmentSuite runs the preview's seed suite (the stage's
// preview.seed, which fills the application with data the people who open it
// need) or its verification suite (the stage's verify, advisory) in a gate pod
// against the entry point's internal address; PREVIEW_URL names it. The commit
// is the primary repository's of the deployment, from the change request's
// branch or the base branch.
func (a *Activities) RunPreviewEnvironmentSuite(ctx context.Context, req PreviewSuiteRequest) (Verification, error) {
	p, err := a.previewOf(ctx, req.PreviewID)
	if err != nil {
		return Verification{}, err
	}
	if a.Verifier == nil {
		return Verification{}, temporal.NewNonRetryableApplicationError("no verifier for the preview's suites", "config", nil)
	}
	if len(p.Entries) == 0 {
		return Verification{Inconclusive: true, Summary: "the preview has no entry point"}, nil
	}
	kind, suite := config.VerifyNamedSuite, req.Stage.PreviewSettings(req.Primary).Seed
	if req.Kind == PreviewSuiteVerify {
		kind, suite = req.Stage.Verify.Kind()
	}
	head, ok := previewSuiteHead(req.Primary, req.Heads)
	if !ok {
		return Verification{Inconclusive: true, Summary: "the preview deploys nothing to run a suite from"}, nil
	}
	repo := head.Repo
	entry := p.Entries[0]
	env := map[string]string{"PREVIEW_URL": strings.TrimSuffix(entry.Upstream, "/"), "PREVIEW_KEY": p.Key}
	if entry.Host != "" {
		env["PREVIEW_PUBLIC_URL"] = entry.URL()
	}
	v, err := a.Verifier.Verify(ctx, VerifyRequest{
		DeploymentID: suiteDeploymentID(p.ID, req.Kind, req.Heads).String(), Repo: repo, BaseBranch: cmp.Or(req.BaseBranch, "main"),
		SHA: head.SHA, Stage: req.Stage.Name, Kind: kind, Suite: suite, URL: entry.Upstream,
		Branch: cmp.Or(head.Branch, req.BaseBranch, "main"), RunID: p.ID.String(), IssueKey: "preview-" + p.Key, Env: env})
	if err != nil {
		return Verification{}, fmt.Errorf("run the %s suite of the preview %s: %w", req.Kind, p.Key, err)
	}
	return v, nil
}

// previewSuiteHead is the commit a preview's suites run from: the primary
// repository's when the preview deploys it, else the first deployed one.
func previewSuiteHead(primary string, heads []domain.PreviewHead) (domain.PreviewHead, bool) {
	for _, h := range heads {
		if strings.EqualFold(h.Repo, primary) {
			return h, true
		}
	}
	if len(heads) > 0 {
		return heads[0], true
	}
	return domain.PreviewHead{}, false
}

// suiteDeploymentID names a suite's run on one set of heads, so that a retry
// adopts its pod and a new head, or the other suite, starts its own.
func suiteDeploymentID(preview uuid.UUID, kind string, heads []domain.PreviewHead) uuid.UUID {
	var b strings.Builder
	b.WriteString(kind)
	for _, h := range heads {
		b.WriteString("|" + h.Repo + "@" + h.SHA)
	}
	return uuid.NewSHA1(preview, []byte(b.String()))
}

// FinishPreviewEnvironment ends a deployment: the preview becomes ready, failed
// or, when the stage had no room, queued again, with what it runs and the
// driver's state, and each change request head gets the frankie/preview status.
// A preview that moved on meanwhile (a person removed it) is left alone.
func (a *Activities) FinishPreviewEnvironment(ctx context.Context, res PreviewEnvironmentResult) error {
	p, err := a.previewOf(ctx, res.PreviewID)
	if err != nil {
		return err
	}
	var to domain.PreviewStatus
	var update store.PreviewUpdate
	var state domain.CheckState
	var description, target string
	var quiet bool
	switch res.Outcome {
	case PreviewDeployReady:
		to, state, target = domain.PreviewReady, domain.CheckSuccess, previewURL(p)
		description = "Preview ready"
		if res.Summary != "" {
			description += ": " + res.Summary
		}
		update = store.PreviewUpdate{Deployed: res.Heads}
	case PreviewDeployFailed:
		// What it was meant to run is what a retry would run: only a new head
		// deploys it again.
		to, state = domain.PreviewFailed, domain.CheckFailure
		description = "The preview failed: " + res.Reason
		// Only heads the driver took are recorded as deployed: a head whose
		// publishing failed is tried again, not taken for done.
		update = store.PreviewUpdate{Deployed: res.Heads, Error: res.Reason}
	case PreviewDeployQueued:
		to, state = domain.PreviewQueued, domain.CheckPending
		description = "Waiting for room for a preview: " + res.Reason
		update = store.PreviewUpdate{Error: res.Reason}
		if p.Error == res.Reason {
			quiet = true // it waited for the same reason before: the status says so
		}
	default:
		return temporal.NewNonRetryableApplicationError("unknown outcome "+res.Outcome, "input", nil)
	}
	if _, err := a.Store.TransitionPreview(ctx, p.ID, domain.PreviewDeploying, to, update); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil // removed, or finished by an earlier attempt of this Activity
		}
		return err
	}
	if quiet {
		return nil
	}
	heads := res.Heads
	if len(heads) == 0 {
		heads = res.Tried
	}
	a.setPreviewStates(ctx, heads, state, truncate(description, 140), target)
	return nil
}

// RemovePreviewEnvironment takes a preview that is being removed down: the
// stage's driver rolls the deployment back with the state its row keeps, using
// the stage that published it (the workflow input's stage only when the row
// has none), and the preview is then removed. A preview that never reached the
// driver has nothing to roll back. Its commit statuses are left as they are.
func (a *Activities) RemovePreviewEnvironment(ctx context.Context, in PreviewEnvironmentInput) error {
	p, err := a.previewOf(ctx, in.PreviewID)
	if err != nil {
		return err
	}
	if p.Status != domain.PreviewRemoving {
		return nil
	}
	heads := p.Deployed
	if len(heads) == 0 {
		heads = p.Desired
	}
	stage, state := in.Stage, p.DriverState
	if stored, raw := unwrapPreviewDriverState(p.DriverState); stored != nil {
		stage, state = *stored, raw
	}
	switch {
	case emptyDriverState(p.DriverState) || len(heads) == 0:
		// It never reached the driver: nothing to roll back.
	case stage.Driver == "":
		a.Log.Warn("a preview is removed without its driver: it has no stage to roll back with", "preview", p.Key)
	default:
		d, err := a.previewDriver(stage)
		if err != nil {
			return err
		}
		req, err := previewRequest(p, stage, heads, state)
		if err != nil {
			return err
		}
		if _, err := d.Rollback(ctx, req); err != nil {
			return driverError("remove the preview on "+stage.Name, err)
		}
	}
	if _, err := a.Store.TransitionPreview(ctx, p.ID, domain.PreviewRemoving, domain.PreviewRemoved, store.PreviewUpdate{}); err != nil && !errors.Is(err, store.ErrConflict) {
		return err
	}
	return nil
}

func emptyDriverState(s json.RawMessage) bool {
	return len(s) == 0 || string(s) == "{}" || string(s) == "null"
}

// truncate cuts s to n bytes, for a commit status description.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n-3]) + "..."
}
