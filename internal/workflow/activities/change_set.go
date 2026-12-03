package activities

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// A change set (M15, D165, D179) is the change requests of one run that changed
// several repositories. A coordinator workflow per project admits one set at a
// time; its members wait in their repositories' merge queues until every one is
// green, then merge back to back in the project's declared order, or are
// reverted when a later one fails.
const (
	// ChangeSetSubmitSignal hands the coordinator a set (from the issue's run).
	ChangeSetSubmitSignal = "change-set-submit"
	// ChangeSetReadySignal tells the coordinator a member is green and holds its
	// queue's head (from a repository's queue).
	ChangeSetReadySignal = "change-set-ready"
	// ChangeSetOutcomeSignal tells the issue's run how its set ended (from the
	// coordinator).
	ChangeSetOutcomeSignal = "change-set-outcome"
	// MergeQueueDecisionSignal tells a queue to merge or release a held
	// member (from the coordinator).
	MergeQueueDecisionSignal = "merge-queue-decision"

	changeSetsWorkflow = "ChangeSets"
)

// ChangeSetsWorkflowID is the ID of a project's coordinator: one per project,
// so only one set is under way at a time and two sets cannot each hold a head
// the other waits for.
func ChangeSetsWorkflowID(projectPrefix string) string { return "change-sets/" + projectPrefix }

// ChangeSetsInput is the project and the sets carried over from the
// coordinator's previous run.
type ChangeSetsInput struct {
	Project string
	Pending []ChangeSetSubmission `json:",omitempty"`
	// Partials are the parts of change sets across issues that wait for the
	// rest of their group (D199).
	Partials []ChangeSetSubmission `json:",omitempty"`
}

// SetMember is one change request of a set, with the queue entry it is
// enqueued as.
type SetMember struct {
	Repo string
	// Dir is the repository's directory in the agent's workspace, for what a
	// person or the coder reads.
	Dir   string
	Entry QueueEntry
}

// ChangeSetSubmission is a set as the issue's run hands it over. Members are in
// the project's declared repository order, the order they merge in.
type ChangeSetSubmission struct {
	SetID string
	// Coordinator is the workflow the members report to.
	Coordinator string
	IssueID     string
	IssueKey    string
	RunID       string
	// WorkflowID is the issue's workflow, which waits for the outcome.
	WorkflowID string
	// StepID and Attempt identify the outcome for the run: the first member's
	// enqueue step and its execution.
	StepID  string
	Attempt int
	Members []SetMember
	// Joint is set on a submission that belongs to a change set across issues
	// (D199): one issue's part of it, which carries that issue's member alone
	// and has no SetID yet, or the set the coordinator formed of the parts,
	// whose members are each an issue's. IssueID, RunID, WorkflowID, StepID and
	// Attempt are then the first member's.
	Joint *JointSubmission `json:",omitempty"`
	// Since is when the coordinator took a part in, so that it drops one whose
	// group never completes.
	Since time.Time `json:",omitzero"`
}

// JointSubmission says which group of issues a part or a formed set belongs to (D199).
type JointSubmission struct {
	StoryID string
	// Members are the issue IDs of the whole group; the set is formed once
	// every one of them has submitted its part.
	Members []string
	// Position is the part's repository's place in the project's merge order.
	Position int
}

// Participant is an issue's run that waits for a submission's outcome.
type Participant struct {
	IssueID    string
	RunID      string
	WorkflowID string
	StepID     string
	Attempt    int
}

// Participants are the runs that wait for the set's outcome: the one run of a
// set made by a run, each member's own run for a set across issues.
func (s ChangeSetSubmission) Participants() []Participant {
	if s.Joint == nil {
		return []Participant{{IssueID: s.IssueID, RunID: s.RunID, WorkflowID: s.WorkflowID, StepID: s.StepID, Attempt: s.Attempt}}
	}
	out := make([]Participant, len(s.Members))
	for i, m := range s.Members {
		out[i] = Participant{IssueID: m.Entry.Issue.IssueID, RunID: m.Entry.RunID, WorkflowID: m.Entry.WorkflowID, StepID: m.Entry.StepID, Attempt: m.Entry.Attempt}
	}
	return out
}

// SetReady is a member's report that it is green and holds its queue's head.
type SetReady struct {
	SetID   string
	Repo    string
	StepID  string
	Attempt int
	// RunID tells the entries of two issues' runs apart in a set across issues
	// (D199), whose members have the same step IDs.
	RunID string `json:",omitempty"`
	// HeadSHA is the commit that passed, BaseSHA the base commit it contains.
	HeadSHA string
	BaseSHA string
}

// How the coordinator answers a held member.
const (
	DecisionMerge   = "merge"
	DecisionRelease = "release"
)

// SetDecision is the coordinator's word to a member's queue.
type SetDecision struct {
	SetID  string
	Kind   string // DecisionMerge or DecisionRelease
	Reason string `json:",omitempty"`
}

// How a change set ended, beyond the queue outcomes (QueueOutcome* kinds, which
// a set that fails before anything merged reports as its failing member's).
const (
	SetOutcomeMerged   = "merged"   // every member merged
	SetOutcomeReverted = "reverted" // a merge failed after earlier ones merged; each was reverted
	SetOutcomeBroken   = "broken"   // a revert failed too
)

// MemberResult is what became of one member.
type MemberResult struct {
	// IssueID is the member's issue, to find its own result in a set across issues (D199).
	IssueID         string `json:",omitempty"`
	Repo            string
	Dir             string
	BaseBranch      string
	ChangeRequestID string
	// Merged is set while the member's change is on the base branch: merged and not
	// reverted.
	Merged   bool
	MergeSHA string `json:",omitempty"`
	BaseSHA  string `json:",omitempty"`
	// Reverted is set when a revert change request took the merge back out.
	Reverted bool `json:",omitempty"`
	// RestoredHead is the commit the member's agent branch was moved to after its
	// revert merged, so that the branch carries the change again on top of the
	// base branch; RestoreProblem says why it could not be (D179).
	RestoredHead   string `json:",omitempty"`
	RestoreProblem string `json:",omitempty"`
}

// ChangeSetOutcome tells the issue's run how its set ended.
type ChangeSetOutcome struct {
	// SetID names the set: the run takes only the outcome of the set it handed
	// over, whatever step IDs and attempts an earlier run of the issue used.
	SetID   string
	StepID  string
	Attempt int
	// RunID names the run the outcome is for, in a set across issues, where
	// each member's run gets its own copy with its own step and attempt (D199).
	RunID string `json:",omitempty"`
	// FailedIssue is the issue of the member that failed, in a set across
	// issues: its run goes back to the coder, the others' wait or follow.
	FailedIssue string `json:",omitempty"`
	// Kind is SetOutcomeMerged, SetOutcomeReverted, SetOutcomeBroken or the
	// failing member's queue outcome (conflict, red, refused, ...).
	Kind string
	// Repo is the member that failed, empty when the set merged. FailedKind is
	// how its queue entry left, when the set was reverted or broken (Kind is
	// then not the failing member's).
	Repo       string   `json:",omitempty"`
	FailedKind string   `json:",omitempty"`
	Reason     string   `json:",omitempty"`
	Feedback   string   `json:",omitempty"`
	Conflicts  []string `json:",omitempty"`
	HeadSHA    string   `json:",omitempty"`
	// Members are the set's members in order, with what became of each.
	Members []MemberResult `json:",omitempty"`
}

// Merged reports whether every member reached the base branch.
func (o ChangeSetOutcome) Merged() bool { return o.Kind == SetOutcomeMerged }

// SubmitMember is a member of a set the issue's run submits.
type SubmitMember struct {
	// Issue is the issue as the member's repository alone sees it.
	Issue     IssueRunInput
	Dir       string
	StepRunID string
	StepID    string
	Attempt   int
	Branch    string
	HeadSHA   string
}

// SubmitSetRequest is the issue's run handing its change requests over as a set.
type SubmitSetRequest struct {
	Issue      IssueRunInput // the primary's
	RunID      string
	WorkflowID string
	// Members are in the project's declared repository order.
	Members []SubmitMember
	Gates   []QueueGate
	Method  domain.MergeMethod
	CILogs  domain.CILogLimits `json:",omitzero"`
	// BatchSize and BatchWait are the snapshot's merge.batch settings (M16);
	// set members ignore them.
	BatchSize int           `json:",omitempty"`
	BatchWait time.Duration `json:",omitempty"`
}

// changeSetNamespace derives a set's ID from the run, so a retried Activity
// records the same set.
var changeSetNamespace = uuid.MustParse("9d1c2b64-5b0e-4f6e-9b0a-6a1f0c7f3e11")

// ChangeSetID is the ID of the set a run hands over at its enqueue step's
// attempt.
func ChangeSetID(runID, stepID string, attempt int) uuid.UUID {
	return uuid.NewSHA1(changeSetNamespace, fmt.Appendf(nil, "%s/%s/%d", runID, stepID, attempt))
}

// SubmitChangeSet records the change requests of a run that changed several
// repositories as one change set and hands it to the project's coordinator
// (signal-with-start): each change request is enqueued when the coordinator
// admits the set (D179). It moves the issue to queued and the members' enqueue
// steps to running, as EnqueueChangeRequest does for one. Idempotent.
func (a *Activities) SubmitChangeSet(ctx context.Context, req SubmitSetRequest) (string, error) {
	issueID, err1 := uuid.Parse(req.Issue.IssueID)
	runID, err2 := uuid.Parse(req.RunID)
	if err := errors.Join(err1, err2); err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if a.Queue == nil {
		return "", temporal.NewNonRetryableApplicationError("the merge queue is not configured", "config", nil)
	}
	if len(req.Members) < 2 {
		return "", temporal.NewNonRetryableApplicationError("a change set has several change requests", "input", nil)
	}
	project, err := a.issueProject(ctx, req.Issue.IssueID, req.Issue.IssueKey)
	if err != nil {
		return "", err
	}
	first := req.Members[0]
	setID := ChangeSetID(req.RunID, first.StepID, first.Attempt)
	if _, err := a.Store.UpsertChangeSet(ctx, store.NewChangeSet{ID: setID, ProjectID: project.ID, IssueID: issueID, RunID: runID}); err != nil {
		return "", err
	}
	coordinator := ChangeSetsWorkflowID(project.KeyPrefix)
	sub := ChangeSetSubmission{SetID: setID.String(), Coordinator: coordinator, IssueID: req.Issue.IssueID, IssueKey: req.Issue.IssueKey,
		RunID: req.RunID, WorkflowID: req.WorkflowID, StepID: first.StepID, Attempt: first.Attempt}

	crs, err := a.Store.ListChangeRequestsForIssue(ctx, issueID)
	if err != nil {
		return "", err
	}
	for _, m := range req.Members {
		var cr *domain.ChangeRequest
		for i := range crs {
			if crs[i].Repo == m.Issue.Repo && crs[i].Branch == m.Branch && crs[i].Status == string(domain.ChangeRequestOpen) {
				cr = &crs[i]
				break
			}
		}
		if cr == nil {
			return "", temporal.NewNonRetryableApplicationError(fmt.Sprintf("no open change request for %s in %s", m.Branch, m.Issue.Repo), "state", nil)
		}
		if err := a.Store.SetChangeRequestChangeSet(ctx, cr.ID, setID); err != nil {
			return "", err
		}
		stepID, err := uuid.Parse(m.StepRunID)
		if err != nil {
			return "", temporal.NewNonRetryableApplicationError("bad step run id", "input", err)
		}
		step, err := a.Store.GetStepRun(ctx, stepID)
		if err != nil {
			return "", err
		}
		if step.Status == domain.ExecPending {
			if _, err := a.Store.TransitionStepRun(ctx, stepID, domain.ExecPending, domain.ExecRunning); err != nil {
				return "", err
			}
		}
		if _, err := a.Store.SetStepRunCommit(ctx, stepID, m.HeadSHA); err != nil {
			return "", err
		}
		sub.Members = append(sub.Members, SetMember{Repo: m.Issue.Repo, Dir: m.Dir, Entry: QueueEntry{
			Issue: m.Issue, RunID: req.RunID, WorkflowID: req.WorkflowID, StepID: m.StepID, Attempt: m.Attempt,
			ChangeRequestID: cr.ID.String(), Number: cr.Number, Branch: m.Branch, HeadSHA: m.HeadSHA,
			Gates: req.Gates, Method: req.Method, CILogs: req.CILogs, BatchSize: req.BatchSize, BatchWait: req.BatchWait,
			Title: fmt.Sprintf("%s: %s (#%d)", req.Issue.IssueKey, req.Issue.Title, cr.Number),
			SetID: sub.SetID, Hold: true, ReportTo: coordinator,
		}})
	}
	if _, err := a.Store.TransitionIssue(ctx, issueID, domain.IssueRunning, domain.IssueQueued); err != nil {
		return "", err
	}
	_, err = a.Queue.SignalWithStartWorkflow(ctx, coordinator, ChangeSetSubmitSignal, sub,
		client.StartWorkflowOptions{ID: coordinator, TaskQueue: a.TaskQueue}, changeSetsWorkflow, ChangeSetsInput{Project: project.KeyPrefix})
	if err != nil {
		return "", fmt.Errorf("submit the change set on %s: %w", coordinator, err)
	}
	return sub.SetID, nil
}

// AdmitResult is whether the coordinator may go on with a set.
type AdmitResult struct {
	Admitted bool
	// Merged are the members of a set across issues whose change request was
	// merged, by hand, before the set was formed (D199): they take no queue,
	// and the coordinator takes them as merged.
	Merged []HandMerged `json:",omitempty"`
	// Reason is why not: the run no longer waits for its set.
	Reason string `json:",omitempty"`
}

// AdmitChangeSet puts every member of a set on its repository's merge queue,
// where each waits for its turn and then holds the head (D179). A set whose
// issue left the queue meanwhile (canceled, or sent back), or whose run is no
// longer the issue's, is stale and not admitted: a retried issue is queued
// again by its new run, and an old set must not take heads for it.
// Idempotent: a queue replaces an entry from the same issue.
func (a *Activities) AdmitChangeSet(ctx context.Context, sub ChangeSetSubmission) (AdmitResult, error) {
	setID, err := uuid.Parse(sub.SetID)
	if err != nil {
		return AdmitResult{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if a.Queue == nil {
		return AdmitResult{}, temporal.NewNonRetryableApplicationError("the merge queue is not configured", "config", nil)
	}
	if sub.Joint != nil {
		// A set across issues exists only from here: the coordinator formed it of
		// the parts its members' runs handed over (D199).
		if err := a.recordJointSet(ctx, setID, sub); err != nil {
			return AdmitResult{}, err
		}
	}
	stale := ""
	var handMerged []HandMerged
	for i, p := range sub.Participants() {
		issueID, err := uuid.Parse(p.IssueID)
		if err != nil {
			return AdmitResult{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
		}
		if sub.Joint != nil {
			// A member merged by hand before the set was formed is merged all the
			// same, as one that is merged while it waits is (D179): the rest of the
			// set goes on, and a set that fails takes it out again (D199).
			if cr, ok, err := a.mergedMemberChangeRequest(ctx, sub.Members[i]); err != nil {
				return AdmitResult{}, err
			} else if ok {
				handMerged = append(handMerged, HandMerged{IssueID: p.IssueID, MergeSHA: cr.MergeSHA})
				continue
			}
		}
		issue, err := a.Store.GetIssue(ctx, issueID)
		if err != nil {
			return AdmitResult{}, err
		}
		if issue.Status != domain.IssueQueued {
			stale = "the issue left the queue"
		} else if run, err := a.Store.GetActiveRunForIssue(ctx, issueID); errors.Is(err, store.ErrNotFound) || (err == nil && run.ID.String() != p.RunID) {
			stale = "the run that handed the change set over is no longer the issue's"
		} else if err != nil {
			return AdmitResult{}, err
		}
		if stale != "" {
			if sub.Joint != nil {
				stale = issue.Key + ": " + stale
			}
			break
		}
	}
	if stale != "" {
		if _, err := a.Store.TransitionChangeSet(ctx, setID, domain.ChangeSetReleased, stale); err != nil {
			return AdmitResult{}, err
		}
		return AdmitResult{Reason: stale}, nil
	}
	if _, err := a.Store.TransitionChangeSet(ctx, setID, domain.ChangeSetAdmitted, ""); err != nil {
		return AdmitResult{}, err
	}
	for _, m := range sub.Members {
		if slices.ContainsFunc(handMerged, func(h HandMerged) bool { return h.IssueID == m.Entry.Issue.IssueID }) {
			continue
		}
		if err := a.signalQueue(ctx, m.Entry); err != nil {
			return AdmitResult{}, err
		}
	}
	return AdmitResult{Admitted: true, Merged: handMerged}, nil
}

// mergedMemberChangeRequest is the member's change request when a person
// already merged it, not part of an earlier round of the set that was reverted.
func (a *Activities) mergedMemberChangeRequest(ctx context.Context, m SetMember) (domain.ChangeRequest, bool, error) {
	id, err := uuid.Parse(m.Entry.ChangeRequestID)
	if err != nil {
		return domain.ChangeRequest{}, false, temporal.NewNonRetryableApplicationError("bad change request id", "input", err)
	}
	cr, err := a.Store.GetChangeRequest(ctx, id)
	if err != nil {
		return domain.ChangeRequest{}, false, err
	}
	return cr, cr.Status == string(domain.ChangeRequestMerged), nil
}

// HandMerged is a member of a set whose change request a person merged before
// the set was formed.
type HandMerged struct {
	IssueID  string
	MergeSHA string `json:",omitempty"`
}

// ChangeSetUpdate moves a set to a status.
type ChangeSetUpdate struct {
	SetID   string
	IssueID string
	Status  domain.ChangeSetStatus
	Reason  string
}

// ChangeSetState is where the set and its issue stand after an update.
type ChangeSetState struct {
	Status domain.ChangeSetStatus
	// IssueQueued is false when the issue left the queue, e.g. it was canceled
	// while the set waited: the members then are not merged.
	IssueQueued bool
}

// RecordChangeSet records the set's progress (D179) and says whether the issue
// still waits for it, which the coordinator asks before it starts to merge.
func (a *Activities) RecordChangeSet(ctx context.Context, up ChangeSetUpdate) (ChangeSetState, error) {
	setID, err1 := uuid.Parse(up.SetID)
	issueID, err2 := uuid.Parse(up.IssueID)
	if err := errors.Join(err1, err2); err != nil {
		return ChangeSetState{}, temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	set, err := a.Store.TransitionChangeSet(ctx, setID, up.Status, up.Reason)
	if err != nil {
		return ChangeSetState{}, err
	}
	issues := []uuid.UUID{issueID}
	var handMerged []uuid.UUID
	if set.StoryID != nil {
		// Every member's issue must still wait for the set (D199).
		crs, err := a.Store.ListChangeSetChangeRequests(ctx, setID)
		if err != nil {
			return ChangeSetState{}, err
		}
		for _, cr := range crs {
			if !slices.Contains(issues, cr.IssueID) {
				issues = append(issues, cr.IssueID)
			}
			if cr.Status == string(domain.ChangeRequestMerged) {
				handMerged = append(handMerged, cr.IssueID)
			}
		}
	}
	for _, id := range issues {
		issue, err := a.Store.GetIssue(ctx, id)
		if err != nil {
			return ChangeSetState{}, err
		}
		// A member merged by hand has its issue merged, not queued (D199).
		if issue.Status != domain.IssueQueued && (issue.Status != domain.IssueMerged || !slices.Contains(handMerged, id)) {
			return ChangeSetState{Status: set.Status}, nil
		}
	}
	return ChangeSetState{Status: set.Status, IssueQueued: true}, nil
}

// ChangeSetFinish ends a set.
type ChangeSetFinish struct {
	SetID   string
	Status  domain.ChangeSetStatus
	Reason  string
	Members []MemberResult
}

// FinishChangeSet ends a set: merged, released, reverted or broken. It is the
// one point where a set is complete, and so where what follows a merged set
// hooks in (D179): the project's release, which records every member's commit
// (D180).
// A reverted member's change request is marked reverted. Idempotent.
func (a *Activities) FinishChangeSet(ctx context.Context, fin ChangeSetFinish) error {
	setID, err := uuid.Parse(fin.SetID)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("bad set id", "input", err)
	}
	for _, m := range fin.Members {
		if !m.Reverted {
			continue
		}
		crID, err := uuid.Parse(m.ChangeRequestID)
		if err != nil {
			return temporal.NewNonRetryableApplicationError("bad change request id", "input", err)
		}
		if err := a.Store.RecordChangeRequestReverted(ctx, crID); err != nil {
			return err
		}
	}
	if _, err := a.Store.TransitionChangeSet(ctx, setID, fin.Status, fin.Reason); err != nil {
		return err
	}
	if fin.Status == domain.ChangeSetMerged {
		set, err := a.Store.GetChangeSet(ctx, setID)
		if err != nil {
			return err
		}
		if set.StoryID != nil {
			// The members' issues are merged now, so the release this asks for
			// contains them (D199).
			if _, err := a.Store.MergeChangeSetIssues(ctx, setID); err != nil {
				return err
			}
		}
		project, err := a.Store.GetProject(ctx, set.ProjectID)
		if err != nil {
			return err
		}
		return a.releaseChangeSet(ctx, project, fin.Members)
	}
	return nil
}

// releaseChangeSet asks for the release of a merged set (D180): the project's
// release, which records the commit each member's merge made and the head of the
// repositories the set did not change (D114). It is the release of the set's
// project, the one of the issue the set was made for (D190).
func (a *Activities) releaseChangeSet(ctx context.Context, project domain.Project, members []MemberResult) error {
	var merged []mergedCommit
	for _, m := range members {
		if m.Merged && m.MergeSHA != "" {
			merged = append(merged, mergedCommit{Repo: m.Repo, BaseBranch: m.BaseBranch, SHA: m.MergeSHA})
		}
	}
	return a.requestProjectRelease(ctx, project, merged...)
}

// The bounds of a change set (D179). A member holds its queue's head from the
// moment it is green until the coordinator answers, and the coordinator answers
// once the last member is green (SetCollectTimeout at most, counted from
// admission) and the members before it merged (SetMergeTimeout each), so the
// hold must outlast both: the coordinator's own bound has to be the one that
// fires, with the accurate reason, and the hold only catches a coordinator
// that is gone, which must not stall a repository for ever.
const (
	// SetCollectTimeout bounds the wait for every member to turn green. A
	// member's own limits (the CI wait is 60 minutes at most, D90) come first, so
	// this only catches a queue that stopped answering.
	SetCollectTimeout = 8 * time.Hour
	// SetMergeTimeout bounds one member's merge, once it was told to.
	SetMergeTimeout = 90 * time.Minute
	// SetHoldTimeout bounds how long a green member holds its queue's head.
	SetHoldTimeout = SetCollectTimeout + 2*SetMergeTimeout
)

// ReleaseSetRequest names a set by the run's enqueue step, for a run that never
// learned its ID.
type ReleaseSetRequest struct {
	RunID   string
	StepID  string
	Attempt int
	Reason  string
}

// ReleaseChangeSet ends a set its run could not hand over (the coordinator
// could not be signaled), so it does not stay pending for ever (invariant 8).
// A set that was never recorded, or that already ended, is left alone.
func (a *Activities) ReleaseChangeSet(ctx context.Context, req ReleaseSetRequest) error {
	if _, err := uuid.Parse(req.RunID); err != nil {
		return temporal.NewNonRetryableApplicationError("bad run id", "input", err)
	}
	id := ChangeSetID(req.RunID, req.StepID, req.Attempt)
	if _, err := a.Store.GetChangeSet(ctx, id); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := a.Store.TransitionChangeSet(ctx, id, domain.ChangeSetReleased, req.Reason)
	return err
}
