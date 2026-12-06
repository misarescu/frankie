package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/guard"
	"github.com/misarescu/frankie/internal/store"
)

// TestsUnchangedRequest is one execution of a tests-unchanged gate (M21, D271):
// the change between BaseSHA, where the run started, and HeadSHA, its last push.
type TestsUnchangedRequest struct {
	RunID     string
	StepRunID string
	BaseSHA   string
	HeadSHA   string
	// Repos, for an issue across several repositories (M15, D175), are the
	// changed repositories; the fields above are then unused and the paths in
	// the result name the repository's directory.
	Repos []GuardRepo `json:",omitempty"`
}

// CheckTestsUnchanged fails a change that deleted, renamed or rewrote a test
// file the base had (guard.ChangedExistingTests, the classifier the
// protected-changes check uses for test files). It reads the provider's diff in
// the control plane, never in the agent's pod, records a tests-unchanged gate
// result and ends the StepRun; a retry of a finished one reports what was
// recorded.
func (a *Activities) CheckTestsUnchanged(ctx context.Context, in IssueRunInput, req TestsUnchangedRequest) (GateOutcome, error) {
	id, err := uuid.Parse(req.StepRunID)
	if err != nil {
		return GateOutcome{}, temporal.NewNonRetryableApplicationError("bad step run id", "input", err)
	}
	step, err := a.Store.GetStepRun(ctx, id)
	if err != nil {
		return GateOutcome{}, err
	}
	if step.Status.Terminal() {
		return a.recordedTestsUnchanged(ctx, step)
	}
	if req.HeadSHA != "" {
		if _, err := a.Store.SetStepRunCommit(ctx, id, req.HeadSHA); err != nil {
			return GateOutcome{}, err
		}
	}
	if _, err := a.Store.TransitionStepRun(ctx, id, domain.ExecPending, domain.ExecRunning); err != nil && step.Status != domain.ExecRunning {
		return GateOutcome{}, err
	}
	d, err := a.changedTests(ctx, in, req)
	if err != nil {
		return GateOutcome{}, err
	}
	verdict, status := domain.GateFail, domain.ExecFailed
	if d.Passed() {
		verdict, status = domain.GatePass, domain.ExecSucceeded
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return GateOutcome{}, err
	}
	if _, err := a.Store.RecordGateResult(ctx, store.NewGateResult{StepRunID: id, Type: domain.GateTestsUnchanged, Policy: domain.GateBlocking,
		Verdict: verdict, Details: raw}); err != nil {
		return GateOutcome{}, err
	}
	if _, err := a.Store.TransitionStepRun(ctx, id, domain.ExecRunning, status); err != nil {
		return GateOutcome{}, err
	}
	return testsUnchangedOutcome(id.String(), d, req), nil
}

// changedTests lists the existing test files the change touched, in one
// repository or in each of an issue's.
func (a *Activities) changedTests(ctx context.Context, in IssueRunInput, req TestsUnchangedRequest) (domain.TestsUnchangedDetails, error) {
	var d domain.TestsUnchangedDetails
	if len(req.Repos) == 0 {
		files, _, incomplete, err := a.changedFiles(ctx, in.Repo, req.BaseSHA, req.HeadSHA)
		if err != nil {
			return d, err
		}
		d.Changed, d.Error = guard.ChangedExistingTests(files), incomplete
		return d, nil
	}
	dirs := repoDirsByName(in.Repos)
	for _, r := range req.Repos {
		files, _, incomplete, err := a.changedFiles(ctx, r.Repo, r.BaseSHA, r.HeadSHA)
		if err != nil {
			return d, fmt.Errorf("%s: %w", r.Repo, err)
		}
		for _, c := range guard.ChangedExistingTests(files) {
			c.File = dirs[r.Repo] + "/" + c.File
			d.Changed = append(d.Changed, c)
		}
		if incomplete != "" {
			d.Error = strings.TrimPrefix(d.Error+"; "+dirs[r.Repo]+": "+incomplete, "; ")
		}
	}
	return d, nil
}

func (a *Activities) recordedTestsUnchanged(ctx context.Context, step domain.StepRun) (GateOutcome, error) {
	results, err := a.Store.ListGateResultsForRun(ctx, step.RunID)
	if err != nil {
		return GateOutcome{}, err
	}
	for _, r := range results {
		if r.StepRunID != step.ID {
			continue
		}
		var d domain.TestsUnchangedDetails
		if err := json.Unmarshal(r.Details, &d); err != nil {
			return GateOutcome{}, fmt.Errorf("decode tests-unchanged details: %w", err)
		}
		return testsUnchangedOutcome(step.ID.String(), d, TestsUnchangedRequest{}), nil
	}
	return GateOutcome{}, fmt.Errorf("tests-unchanged gate %s is %s but has no result", step.ID, step.Status)
}

// testsUnchangedOutcome tells the workflow, and the agent sent back, which
// existing tests the change touched.
func testsUnchangedOutcome(stepRunID string, d domain.TestsUnchangedDetails, req TestsUnchangedRequest) GateOutcome {
	out := GateOutcome{StepRunID: stepRunID, Passed: d.Passed()}
	switch {
	case len(d.Changed) > 0:
		files := make([]string, len(d.Changed))
		for i, c := range d.Changed {
			files[i] = fmt.Sprintf("%s (%s)", c.File, c.Status)
		}
		list := strings.Join(files, ", ")
		out.Summary = "changed existing test files: " + list
		restore := ""
		if req.BaseSHA != "" && len(req.Repos) == 0 {
			restore = fmt.Sprintf(" (`git checkout %s -- <file>` restores a file as it was)", req.BaseSHA)
		}
		out.Feedback = fmt.Sprintf("Your change modified, renamed or deleted test files that already existed: %s. "+
			"A refactoring keeps behavior, and these tests are what defines it, so they must stay exactly as they were. "+
			"Restore them%s and change the code until they pass as written. You may add new test files, or add new tests to "+
			"an existing file without touching the lines already there. If a test cannot stay as it is, say which and why in your final message.\n", list, restore)
	case d.Error != "":
		out.Summary, out.Inconclusive = d.Error, true
	default:
		out.Summary = "no existing test file changed"
	}
	return out
}
