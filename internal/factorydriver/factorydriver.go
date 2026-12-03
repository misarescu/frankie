// Package factorydriver runs the tools of the factory-driver MCP server for an
// agent session (M17, D211). The runner in the agent's pod serves the server
// and holds no credential and no database: it relays each call to the control
// plane, which executes it here, scoped to the session's project and, for a
// release agent, its release.
//
// The tools read Postgres and record one thing, a proposal on a human gate
// (propose_rollout_step). Nothing here deploys, promotes or decides.
package factorydriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner/askhuman"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// Store is what the tools read and write; *store.Store satisfies it.
type Store interface {
	GetRelease(ctx context.Context, id uuid.UUID) (domain.Release, error)
	ListReleases(ctx context.Context, projectID uuid.UUID, limit int) ([]domain.Release, error)
	ListDeployments(ctx context.Context, releaseID uuid.UUID) ([]domain.Deployment, error)
	GetFlag(ctx context.Context, projectID uuid.UUID, key domain.FlagKey) (domain.Flag, error)
	ListFlagRuns(ctx context.Context, id uuid.UUID) ([]domain.Run, error)
	ListStepRuns(ctx context.Context, runID uuid.UUID) ([]domain.StepRun, error)
	GetApproval(ctx context.Context, stepRunID uuid.UUID) (domain.Approval, error)
	ListPendingFlagGates(ctx context.Context, projectID uuid.UUID) ([]store.FlagGate, error)
	SetApprovalAdvice(ctx context.Context, stepRunID uuid.UUID, advice domain.Advice) (domain.Approval, error)
}

// Scope is what a session may see: its project, the release it belongs to (nil
// for a session that belongs to none), and who its proposals are by.
type Scope = activities.FactoryScope

// Driver executes the tools.
type Driver struct {
	Store Store
	// Now is the clock; default time.Now.
	Now func() time.Time
}

var (
	// maxProposalReason caps the reason a proposal keeps.
	maxProposalReason = 2000
	// stageSearch is how many of the project's latest releases stage_status
	// looks through when the session has no release.
	stageSearch = 20
	// historyRuns is how many of a flag's rollout runs its status lists.
	historyRuns = 3
)

// Call runs one tool and returns its result as JSON text. An error is the
// reason the call failed, written for the agent to read.
func (d *Driver) Call(ctx context.Context, scope Scope, tool string, arguments json.RawMessage) (string, error) {
	if scope.ProjectID == uuid.Nil {
		return "", errors.New("this session has no project")
	}
	var out any
	var err error
	switch tool {
	case askhuman.ToolReleaseStatus:
		out, err = d.releaseStatus(ctx, scope)
	case askhuman.ToolStageStatus:
		var a struct{ Stage string }
		if err = decode(arguments, &a); err == nil {
			out, err = d.stageStatus(ctx, scope, strings.TrimSpace(a.Stage))
		}
	case askhuman.ToolFlagRolloutStatus:
		var a struct{ Flag string }
		if err = decode(arguments, &a); err == nil {
			out, err = d.flagRolloutStatus(ctx, scope, strings.TrimSpace(a.Flag))
		}
	case askhuman.ToolProposeStep:
		var a struct{ Flag, Step, Decision, Reason string }
		if err = decode(arguments, &a); err == nil {
			out, err = d.proposeStep(ctx, scope, a.Flag, a.Step, a.Decision, a.Reason)
		}
	default:
		return "", fmt.Errorf("unknown tool %q", tool)
	}
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode the result: %w", err)
	}
	return string(b), nil
}

func decode(arguments json.RawMessage, into any) error {
	if len(arguments) == 0 {
		return nil
	}
	if err := json.Unmarshal(arguments, into); err != nil {
		return fmt.Errorf("the arguments are not valid: %w", err)
	}
	return nil
}

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// release is the session's release, which must belong to the session's project.
func (d *Driver) release(ctx context.Context, scope Scope) (domain.Release, error) {
	if scope.ReleaseID == nil {
		return domain.Release{}, errors.New("this session belongs to no release; read a stage with stage_status or a flag with flag_rollout_status")
	}
	rel, err := d.Store.GetRelease(ctx, *scope.ReleaseID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rel.ProjectID != scope.ProjectID) {
		return domain.Release{}, errors.New("the session's release was not found in this project")
	}
	if err != nil {
		return domain.Release{}, errors.New("the release could not be read; try again")
	}
	return rel, nil
}

// deploymentView is a deployment as the agent reads it.
type deploymentView struct {
	Stage             string                `json:"stage"`
	Repo              string                `json:"repo,omitempty"`
	Driver            string                `json:"driver"`
	Phase             domain.ReleaseStatus  `json:"phase"`
	Message           string                `json:"message,omitempty"`
	StartedAt         *time.Time            `json:"started_at,omitempty"`
	FinishedAt        *time.Time            `json:"finished_at,omitempty"`
	Verification      *domain.Verification  `json:"verification,omitempty"`
	FlagVerifications []domain.Verification `json:"flag_verifications,omitempty"`
	NotDeployed       []string              `json:"not_deployed,omitempty"`
}

func viewOf(dep domain.Deployment) deploymentView {
	return deploymentView{Stage: dep.Stage, Repo: dep.Repo, Driver: dep.Driver, Phase: dep.Status, Message: dep.Reason,
		StartedAt: dep.StartedAt, FinishedAt: dep.FinishedAt, Verification: dep.Verification,
		FlagVerifications: dep.FlagVerifications, NotDeployed: dep.NotDeployed}
}

func (d *Driver) releaseStatus(ctx context.Context, scope Scope) (any, error) {
	rel, err := d.release(ctx, scope)
	if err != nil {
		return nil, err
	}
	deps, err := d.Store.ListDeployments(ctx, rel.ID)
	if err != nil {
		return nil, errors.New("the release's deployments could not be read; try again")
	}
	type versionView struct {
		Repo    string `json:"repo"`
		Version string `json:"version,omitempty"`
		Bump    string `json:"bump,omitempty"`
	}
	versions := make([]versionView, 0, len(rel.Versions))
	for _, v := range rel.Versions {
		versions = append(versions, versionView{Repo: v.Repo, Version: v.Version, Bump: string(v.Bump)})
	}
	stages := make([]deploymentView, 0, len(deps))
	for _, dep := range deps {
		stages = append(stages, viewOf(dep))
	}
	return struct {
		ID         uuid.UUID            `json:"id"`
		Repo       string               `json:"repo"`
		SHA        string               `json:"sha"`
		Status     domain.ReleaseStatus `json:"status"`
		Message    string               `json:"message,omitempty"`
		Issues     int                  `json:"issues"`
		Version    string               `json:"version,omitempty"`
		Versions   []versionView        `json:"versions,omitempty"`
		CreatedAt  time.Time            `json:"created_at"`
		FinishedAt *time.Time           `json:"finished_at,omitempty"`
		Stages     []deploymentView     `json:"stages"`
	}{rel.ID, rel.Repo, rel.SHA, rel.Status, rel.Reason, len(rel.IssueIDs), rel.Version, versions, rel.CreatedAt, rel.FinishedAt, stages}, nil
}

func (d *Driver) stageStatus(ctx context.Context, scope Scope, stage string) (any, error) {
	if stage == "" {
		return nil, errors.New("stage is required")
	}
	var rels []domain.Release
	if scope.ReleaseID != nil {
		rel, err := d.release(ctx, scope)
		if err != nil {
			return nil, err
		}
		rels = []domain.Release{rel}
	} else {
		var err error
		if rels, err = d.Store.ListReleases(ctx, scope.ProjectID, stageSearch); err != nil {
			return nil, errors.New("the project's releases could not be read; try again")
		}
	}
	for _, rel := range rels {
		deps, err := d.Store.ListDeployments(ctx, rel.ID)
		if err != nil {
			return nil, errors.New("the release's deployments could not be read; try again")
		}
		for _, dep := range deps {
			if dep.Stage != stage {
				continue
			}
			// A release has one deployment for each stage.
			return struct {
				Release    uuid.UUID            `json:"release"`
				SHA        string               `json:"sha"`
				Status     domain.ReleaseStatus `json:"release_status"`
				Stage      string               `json:"stage"`
				Deployed   bool                 `json:"deployed"`
				Deployment deploymentView       `json:"deployment"`
			}{rel.ID, rel.SHA, rel.Status, stage, true, viewOf(dep)}, nil
		}
	}
	if scope.ReleaseID != nil {
		return struct {
			Stage    string `json:"stage"`
			Deployed bool   `json:"deployed"`
			Message  string `json:"message"`
		}{stage, false, "this release has no deployment at the stage yet: it has not reached it, or the project has no stage of that name"}, nil
	}
	return struct {
		Stage    string `json:"stage"`
		Deployed bool   `json:"deployed"`
		Message  string `json:"message"`
	}{stage, false, fmt.Sprintf("none of the project's %d latest releases has a deployment at the stage", stageSearch)}, nil
}

// flag is the project's flag of that key.
func (d *Driver) flag(ctx context.Context, scope Scope, key string) (domain.Flag, error) {
	if key == "" {
		return domain.Flag{}, errors.New("flag is required")
	}
	f, err := d.Store.GetFlag(ctx, scope.ProjectID, domain.FlagKey(key))
	if errors.Is(err, store.ErrNotFound) {
		return domain.Flag{}, fmt.Errorf("this project has no flag %q", key)
	}
	if err != nil {
		return domain.Flag{}, errors.New("the flag could not be read; try again")
	}
	return f, nil
}

// flagSteps are the steps of the flag's rollout as its row kept them.
func flagSteps(f domain.Flag) ([]config.RolloutStep, error) {
	if len(f.Stage) == 0 {
		return nil, nil
	}
	var st struct{ Steps []config.RolloutStep }
	if err := json.Unmarshal(f.Stage, &st); err != nil {
		return nil, errors.New("the flag's rollout steps could not be decoded")
	}
	return st.Steps, nil
}

func (d *Driver) flagRolloutStatus(ctx context.Context, scope Scope, key string) (any, error) {
	f, err := d.flag(ctx, scope, key)
	if err != nil {
		return nil, err
	}
	steps, err := flagSteps(f)
	if err != nil {
		return nil, err
	}
	gates, err := d.Store.ListPendingFlagGates(ctx, scope.ProjectID)
	if err != nil {
		return nil, errors.New("the rollout's gates could not be read; try again")
	}
	type gateView struct {
		Step      string         `json:"step"`
		Reason    string         `json:"reason"`
		ExpiresAt time.Time      `json:"expires_at"`
		Advice    *domain.Advice `json:"advice,omitempty"`
	}
	var pending *gateView
	for _, g := range gates {
		if g.FlagKey != f.Key {
			continue
		}
		pending = &gateView{Step: g.Step, Reason: g.Reason, ExpiresAt: g.ExpiresAt}
		if ap, err := d.Store.GetApproval(ctx, g.StepRunID); err == nil {
			pending.Advice = ap.Advice
		}
	}

	type stepView struct {
		Step  string `json:"step"`
		Gate  string `json:"gate"`
		State string `json:"state"` // done, waiting or next
	}
	next := activities.NextFlagStep(steps, f.State, f.Percentage)
	views := make([]stepView, 0, len(steps))
	for i, st := range steps {
		gate := "human"
		if !st.Approval() {
			gate = "none"
		}
		state := "next"
		switch {
		case i < next:
			state = "done"
		case pending != nil && pending.Step == st.ID():
			state = "waiting"
		}
		views = append(views, stepView{Step: st.ID(), Gate: gate, State: state})
	}
	current := ""
	if pending != nil {
		current = pending.Step
	} else if next < len(steps) {
		current = steps[next].ID()
	}

	type historyView struct {
		Step       string                `json:"step"`
		Status     domain.ExecStatus     `json:"status"`
		Decision   domain.ApprovalStatus `json:"decision,omitempty"`
		DecidedBy  string                `json:"decided_by,omitempty"`
		Comment    string                `json:"comment,omitempty"`
		DecidedAt  *time.Time            `json:"decided_at,omitempty"`
		Advice     *domain.Advice        `json:"advice,omitempty"`
		StartedAt  *time.Time            `json:"started_at,omitempty"`
		FinishedAt *time.Time            `json:"finished_at,omitempty"`
	}
	runs, err := d.Store.ListFlagRuns(ctx, f.ID)
	if err != nil {
		return nil, errors.New("the rollout's runs could not be read; try again")
	}
	history := []historyView{}
	// Oldest first: the runs come newest first.
	latestRuns := runs[:min(len(runs), historyRuns)]
	for i := len(latestRuns) - 1; i >= 0; i-- {
		run := latestRuns[i]
		srs, err := d.Store.ListStepRuns(ctx, run.ID)
		if err != nil {
			return nil, errors.New("the rollout's steps could not be read; try again")
		}
		for _, sr := range srs {
			h := historyView{Step: sr.StepID, Status: sr.Status, StartedAt: sr.StartedAt, FinishedAt: sr.FinishedAt}
			if sr.Kind == domain.StepGate {
				if ap, err := d.Store.GetApproval(ctx, sr.ID); err == nil {
					h.Decision, h.DecidedBy, h.Comment, h.DecidedAt, h.Advice = ap.Status, ap.DecidedBy, ap.Comment, ap.DecidedAt, ap.Advice
				}
			}
			history = append(history, h)
		}
	}
	return struct {
		Flag        string        `json:"flag"`
		State       string        `json:"state"`
		Percentage  int           `json:"percentage,omitempty"`
		Held        string        `json:"held_reason,omitempty"`
		Steps       []stepView    `json:"steps"`
		CurrentStep string        `json:"current_step,omitempty"`
		Gate        *gateView     `json:"pending_gate,omitempty"`
		History     []historyView `json:"history"`
		AtFullSince *time.Time    `json:"at_full_since,omitempty"`
	}{string(f.Key), string(f.State), f.Percentage, f.HeldReason, views, current, pending, history, f.AtFullSince}, nil
}

func (d *Driver) proposeStep(ctx context.Context, scope Scope, flag, step, decision, reason string) (any, error) {
	step, reason = strings.TrimSpace(step), strings.TrimSpace(reason)
	if !domain.ValidAdviceDecision(decision) {
		return nil, fmt.Errorf("decision must be %s or %s", domain.AdviceAdvance, domain.AdviceHold)
	}
	if step == "" || reason == "" {
		return nil, errors.New("step and reason are required")
	}
	f, err := d.flag(ctx, scope, strings.TrimSpace(flag))
	if err != nil {
		return nil, err
	}
	gates, err := d.Store.ListPendingFlagGates(ctx, scope.ProjectID)
	if err != nil {
		return nil, errors.New("the rollout's gates could not be read; try again")
	}
	var gate *store.FlagGate
	var waiting []string
	for i, g := range gates {
		if g.FlagKey != f.Key {
			continue
		}
		waiting = append(waiting, g.Step)
		if g.Step == step {
			gate = &gates[i]
		}
	}
	if gate == nil {
		if len(waiting) == 0 {
			return nil, fmt.Errorf("no gate of flag %q waits for a decision, so there is nothing to propose for step %q", f.Key, step)
		}
		return nil, fmt.Errorf("no gate waits at step %q of flag %q; the gate waits at %s", step, f.Key, strings.Join(waiting, ", "))
	}
	if len([]rune(reason)) > maxProposalReason {
		reason = string([]rune(reason)[:maxProposalReason]) + "..."
	}
	advice := domain.Advice{By: scope.By, Decision: decision, Reason: reason, At: d.now().UTC()}
	if _, err := d.Store.SetApprovalAdvice(ctx, gate.StepRunID, advice); errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("the gate at step %q of flag %q was decided meanwhile; nothing is recorded", step, f.Key)
	} else if err != nil {
		return nil, errors.New("the proposal could not be recorded; try again")
	}
	return struct {
		Recorded bool   `json:"recorded"`
		Flag     string `json:"flag"`
		Step     string `json:"step"`
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}{true, string(f.Key), step, decision, "The proposal is shown on the gate. A person decides it; a later proposal replaces this one."}, nil
}
