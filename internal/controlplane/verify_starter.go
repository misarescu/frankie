package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// VerifyStart is a request for a Verify run (M20, D249); see
// activities.VerifyStart.
type VerifyStart = activities.VerifyStart

// workflowExecutor is the part of the Temporal client a starter uses.
type workflowExecutor interface {
	ExecuteWorkflow(ctx context.Context, options client.StartWorkflowOptions, workflow any, args ...any) (client.WorkflowRun, error)
}

// VerifyStarter creates Verify runs and starts their workflows (M20, D249). The
// API starts a run on demand with it, and the schedule and the release hook
// that follow use the same one: it checks that the target exists and may be
// started the way asked, that no run of it is active, and records the run
// before the workflow that runs it.
type VerifyStarter struct {
	Store *store.Store
	// Files reads the project's config from its primary repository.
	Files snapshot.FileReader
	// Client starts the workflow.
	Client workflowExecutor
}

var (
	_ activities.VerifyStarter = (*VerifyStarter)(nil)
	_ activities.VerifyCreator = (*VerifyStarter)(nil)
)

// Start creates the run and starts VerifyRun. It returns the run's id, or one
// of activities.ErrVerifyTargetUnknown, ErrVerifyNotOnDemand, ErrVerifyTargetBusy
// and ErrVerifyConfig (wrapped with what to fix) when the run cannot start.
// Two requests at once for one target may both pass the check for an active
// run; the second then runs beside the first, which costs a run and breaks
// nothing, because findings are filed per fingerprint.
func (v *VerifyStarter) Start(ctx context.Context, in VerifyStart) (uuid.UUID, error) {
	input, err := v.Create(ctx, in)
	if err != nil {
		return uuid.Nil, err
	}
	id, _ := uuid.Parse(input.VerifyRunID)
	_, err = v.Client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                    activities.VerifyRunWorkflowID(id),
		TaskQueue:             workflow.TaskQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, workflow.VerifyRun, input)
	if err != nil {
		// The run would wait for a workflow that never starts, and the target
		// would stay busy: end it.
		_, ferr := v.Store.FinishVerifyRun(context.WithoutCancel(ctx), store.FinishVerifyRun{ID: id, Status: domain.VerifyError,
			Summary: "the run could not be started: " + err.Error()})
		return uuid.Nil, fmt.Errorf("verify: start the workflow: %w", errors.Join(err, ferr))
	}
	return id, nil
}

// Create makes the run's row, after the checks Start makes, and returns the
// input of the workflow that runs it, which the caller starts (D251). A Target
// left empty is the first target of the project's config that allows runs on
// demand, for a proof run of a draft map.
func (v *VerifyStarter) Create(ctx context.Context, in VerifyStart) (activities.VerifyRunInput, error) {
	primary, err := v.Store.GetPrimaryRepoForProject(ctx, in.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return activities.VerifyRunInput{}, fmt.Errorf("%w: the project has no primary repository", activities.ErrVerifyConfig)
	}
	if err != nil {
		return activities.VerifyRunInput{}, fmt.Errorf("verify: primary repository: %w", err)
	}
	ref := cmp.Or(in.Ref, primary.BaseBranch)
	raw, found, err := v.Files.FileAt(ctx, primary.FullName, config.ProjectConfigPath, ref)
	if err != nil {
		return activities.VerifyRunInput{}, fmt.Errorf("verify: read %s of %s at %s: %w", config.ProjectConfigPath, primary.FullName, ref, err)
	}
	var project config.Project
	if found {
		if project, err = config.ParseProject(raw, math.MaxInt); err != nil {
			return activities.VerifyRunInput{}, fmt.Errorf("%w: %w", activities.ErrVerifyConfig, err)
		}
	}
	if in.Target == "" {
		for _, t := range project.Verify.Targets {
			if t.OnDemandAllowed() {
				in.Target = t.Name
				break
			}
		}
	}
	target, ok := project.Verify.Target(in.Target)
	switch {
	case !ok:
		return activities.VerifyRunInput{}, fmt.Errorf("%w: %q is not in verify.targets of %s at %s", activities.ErrVerifyTargetUnknown, in.Target, primary.FullName, ref)
	case in.Trigger == domain.VerifyTriggerOnDemand && !target.OnDemandAllowed():
		return activities.VerifyRunInput{}, fmt.Errorf("%w: %q has onDemand: false", activities.ErrVerifyNotOnDemand, in.Target)
	}
	active, err := v.Store.ListActiveVerifyRuns(ctx, in.ProjectID, in.Target)
	if err != nil {
		return activities.VerifyRunInput{}, fmt.Errorf("verify: active runs: %w", err)
	}
	if len(active) > 0 {
		return activities.VerifyRunInput{}, fmt.Errorf("%w: run %s of %q is %s", activities.ErrVerifyTargetBusy, active[0].ID, in.Target, active[0].Status)
	}

	budget := cmp.Or(target.BudgetUSD, config.DefaultVerifyBudgetUSD)
	if in.BudgetCapUSD > 0 {
		budget = min(budget, in.BudgetCapUSD)
	}
	id := domain.NewID()
	_, err = v.Store.CreateVerifyRun(ctx, store.NewVerifyRun{ID: id, ProjectID: in.ProjectID, Target: in.Target, Trigger: in.Trigger,
		ReleaseID: in.ReleaseID, BudgetUSD: budget,
		TemporalWorkflowID: activities.VerifyRunWorkflowID(id), RequestedBy: in.By})
	if err != nil {
		return activities.VerifyRunInput{}, fmt.Errorf("verify: create the run: %w", err)
	}
	input := activities.VerifyRunInput{VerifyRunID: id.String(), ProjectID: in.ProjectID.String(), Target: in.Target, Trigger: in.Trigger, Ref: in.Ref,
		Changes: in.Changes, MaxJourneys: in.MaxJourneys, BudgetCapUSD: in.BudgetCapUSD}
	if in.ReleaseID != uuid.Nil {
		input.ReleaseID = in.ReleaseID.String()
	}
	return input, nil
}
