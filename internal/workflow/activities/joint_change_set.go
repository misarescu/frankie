package activities

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// A change set across issues (M15.1, D191, D199) is the change requests of the
// sub-issues of one story that are joined by `together` dependencies. Each
// sub-issue runs on its own, in its own repository, and hands its part to the
// project's coordinator when its run reaches the merge queue step; the
// coordinator forms the set once every part is in and admits it as it does any
// set (D179).

// JointSetID is the ID of a set across issues, derived from the parts it was
// formed of, so a retried Activity records the same set; a later round of the
// same group, whose members enqueue again, has other attempts and so another ID.
func JointSetID(storyID string, parts []Participant) uuid.UUID {
	var b strings.Builder
	b.WriteString(storyID)
	for _, p := range parts {
		fmt.Fprintf(&b, "|%s/%s/%s/%d", p.IssueID, p.RunID, p.StepID, p.Attempt)
	}
	return uuid.NewSHA1(changeSetNamespace, []byte(b.String()))
}

// JointPartRequest is one sub-issue's run handing its change request to the
// change set it is a member of (D199): what EnqueueRequest is for a change
// request that merges alone.
type JointPartRequest struct {
	Issue      IssueRunInput // names the group in Joint
	RunID      string
	StepRunID  string
	WorkflowID string // the issue's workflow, which waits for the outcome
	StepID     string
	Attempt    int
	Branch     string
	HeadSHA    string // the commit the run's gates passed
	Gates      []QueueGate
	Method     domain.MergeMethod
	CILogs     domain.CILogLimits `json:",omitzero"`
	BatchSize  int                `json:",omitempty"` // the snapshot's merge.batch.maxSize (M16)
	BatchWait  time.Duration      `json:",omitempty"` // the snapshot's merge.batch.wait (M16)
}

// SubmitJointPart moves the issue to queued and hands the coordinator the
// issue's part of its change set (signal-with-start). Nothing enters a merge
// queue yet: the coordinator forms the set when the last part is in. A group
// with a canceled member can never complete, so the run fails now instead of
// waiting for it. A change request a person already merged by hand is handed
// over all the same (D199). Idempotent: the coordinator keeps one part per issue.
func (a *Activities) SubmitJointPart(ctx context.Context, req JointPartRequest) error {
	issueID, err1 := uuid.Parse(req.Issue.IssueID)
	stepID, err2 := uuid.Parse(req.StepRunID)
	if err := errors.Join(err1, err2); err != nil {
		return temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if a.Queue == nil {
		return temporal.NewNonRetryableApplicationError("the merge queue is not configured", "config", nil)
	}
	joint := req.Issue.Joint
	if joint == nil || len(joint.Members) < 2 || !slices.Contains(joint.Members, req.Issue.IssueID) {
		return temporal.NewNonRetryableApplicationError("the issue is not a member of a change set across issues", "input", nil)
	}
	for _, id := range joint.Members {
		if id == req.Issue.IssueID {
			continue
		}
		memberID, err := uuid.Parse(id)
		if err != nil {
			return temporal.NewNonRetryableApplicationError("bad id", "input", err)
		}
		member, err := a.Store.GetIssue(ctx, memberID)
		if err != nil {
			return err
		}
		if member.Status == domain.IssueCanceled {
			return temporal.NewNonRetryableApplicationError(fmt.Sprintf("%s, which this change set merges with, was canceled, so it cannot merge as one", member.Key), "state", nil)
		}
	}
	project, err := a.issueProject(ctx, req.Issue.IssueID, req.Issue.IssueKey)
	if err != nil {
		return err
	}
	crs, err := a.Store.ListChangeRequestsForIssue(ctx, issueID)
	if err != nil {
		return err
	}
	var cr *domain.ChangeRequest
	for i := range crs {
		if crs[i].Repo != req.Issue.Repo || crs[i].Branch != req.Branch {
			continue
		}
		switch crs[i].Status {
		case string(domain.ChangeRequestOpen):
			cr = &crs[i]
		case string(domain.ChangeRequestMerged):
			// A person merged it by hand before the set was formed: the part is still
			// handed over, so that the others do not wait for it for ever, and the
			// coordinator takes it as merged (AdmitChangeSet, D199).
			if cr == nil && crs[i].RevertOf == nil {
				cr = &crs[i]
			}
		}
		if cr != nil && cr.Status == string(domain.ChangeRequestOpen) {
			break
		}
	}
	if cr == nil {
		return temporal.NewNonRetryableApplicationError(fmt.Sprintf("no open change request for %s", req.Branch), "state", nil)
	}
	step, err := a.Store.GetStepRun(ctx, stepID)
	if err != nil {
		return err
	}
	if step.Status == domain.ExecPending {
		if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil {
			return err
		}
	}
	if _, err := a.Store.SetStepRunCommit(ctx, stepID, req.HeadSHA); err != nil {
		return err
	}
	if _, err := a.Store.TransitionIssue(ctx, issueID, domain.IssueRunning, domain.IssueQueued); err != nil {
		return err
	}
	coordinator := ChangeSetsWorkflowID(project.KeyPrefix)
	part := ChangeSetSubmission{
		Coordinator: coordinator, IssueID: req.Issue.IssueID, IssueKey: req.Issue.IssueKey, RunID: req.RunID, WorkflowID: req.WorkflowID,
		StepID: req.StepID, Attempt: req.Attempt,
		Joint: &JointSubmission{StoryID: joint.StoryID, Members: joint.Members, Position: joint.Position},
		Members: []SetMember{{Repo: req.Issue.Repo, Entry: QueueEntry{
			Issue: req.Issue, RunID: req.RunID, WorkflowID: req.WorkflowID, StepID: req.StepID, Attempt: req.Attempt,
			ChangeRequestID: cr.ID.String(), Number: cr.Number, Branch: req.Branch, HeadSHA: req.HeadSHA,
			Gates: req.Gates, Method: req.Method, CILogs: req.CILogs, BatchSize: req.BatchSize, BatchWait: req.BatchWait,
			Title: fmt.Sprintf("%s: %s (#%d)", req.Issue.IssueKey, req.Issue.Title, cr.Number),
		}}},
	}
	_, err = a.Queue.SignalWithStartWorkflow(ctx, coordinator, ChangeSetSubmitSignal, part,
		client.StartWorkflowOptions{ID: coordinator, TaskQueue: a.TaskQueue}, changeSetsWorkflow, ChangeSetsInput{Project: project.KeyPrefix})
	if err != nil {
		return fmt.Errorf("hand the change set's part over to %s: %w", coordinator, err)
	}
	return nil
}

// recordJointSet records the set the coordinator formed of the parts of a
// change set across issues and makes each member's change request one of its
// members. Its project, issue and run are the first member's: the coordinator
// put the first by merge order there. Idempotent.
func (a *Activities) recordJointSet(ctx context.Context, setID uuid.UUID, sub ChangeSetSubmission) error {
	storyID, err1 := uuid.Parse(sub.Joint.StoryID)
	issueID, err2 := uuid.Parse(sub.IssueID)
	runID, err3 := uuid.Parse(sub.RunID)
	if err := errors.Join(err1, err2, err3); err != nil {
		return temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	project, err := a.issueProject(ctx, sub.IssueID, sub.IssueKey)
	if err != nil {
		return err
	}
	if _, err := a.Store.UpsertChangeSet(ctx, store.NewChangeSet{ID: setID, ProjectID: project.ID, IssueID: issueID, RunID: runID, StoryID: &storyID}); err != nil {
		return err
	}
	for _, m := range sub.Members {
		crID, err := uuid.Parse(m.Entry.ChangeRequestID)
		if err != nil {
			return temporal.NewNonRetryableApplicationError("bad change request id", "input", err)
		}
		if err := a.Store.SetChangeRequestChangeSet(ctx, crID, setID); err != nil {
			return err
		}
	}
	return nil
}
