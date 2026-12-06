package domain

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// SchedIssue is an issue as the scheduler sees it (D62).
type SchedIssue struct {
	ID       uuid.UUID
	Key      string
	Type     IssueType
	ParentID *uuid.UUID
	Status   IssueStatus
	Priority int
	Number   int
	// Requested is set when someone asked to start this issue; a request on a
	// parent covers everything under it.
	Requested bool
	// Stopped is set while a person's stop holds the issue (D226): it does not
	// start, even under a requested parent, until someone starts it again.
	Stopped bool
	// PlanWaiting is set while a plan of the issue's sub-issues waits for a
	// person or is being written (D274): the issue is a parent that waits for
	// them, and does not run again.
	PlanWaiting bool
	// Busy is set while the issue holds a slot: it has an active run, or the
	// scheduler started it moments ago and its run does not exist yet.
	Busy bool
	// NeedsApproval is set when a person must approve the issue's spec before it
	// runs (D64); SpecRejected while a rejection holds the draft.
	NeedsApproval bool
	SpecRejected  bool
	// HasProposal is set while a refining issue's refined spec waits for approval (D66).
	HasProposal bool
	// ReleaseNotNeeded is set when the release that would carry the issue's merged
	// change declares no stage for its repository (D199): a dependent that waits
	// for its release (D191) takes its merge as its release.
	ReleaseNotNeeded bool
	// TriageMode is the project's triage setting (D220, D270): "", off, auto or
	// confirm. TriageLabelled is set when a label of the issue picks its
	// workflow, which skips triage. TriageState is the state of the issue's
	// triage decision, empty when it has none.
	TriageMode     string
	TriageLabelled bool
	TriageState    TriageState
}

// NeedsTriage reports whether triage must pick the issue's workflow before it
// runs (D270): the project turned it on, no label names the workflow and no
// decision exists yet. Whether the project has two workflows to pick between
// is for whoever starts the triage to check.
func (is SchedIssue) NeedsTriage() bool {
	return (is.TriageMode == TriageAuto || is.TriageMode == TriageConfirm) && !is.TriageLabelled && is.TriageState == ""
}

// Waiting says why a requested issue does not start now.
type Waiting struct {
	Key    string
	Reason string
}

// SchedulePlan is what the scheduler does in one pass.
type SchedulePlan struct {
	Start   []SchedIssue // in order, at most the free slots
	Waiting []Waiting    // requested runnable issues that do not start, with why
	// MakeReady are requested drafts whose spec needs no approval: they become
	// ready now (D64), and may be in Start too.
	MakeReady []SchedIssue
	// Refine are requested drafts whose spec needs approval: the refiner runs
	// first (D66). Each takes a slot, like a start.
	Refine []SchedIssue
	// AwaitingApproval are refining issues whose refined spec waits for a person (D66).
	AwaitingApproval []SchedIssue
	// Triage are issues that would start but need their workflow picked first
	// (D220, D270): triage runs on each, taking a slot like a start.
	Triage []SchedIssue
}

// Runnable reports whether an issue runs a workflow itself: a leaf, whatever its
// type label (D214). Parents only group their children (D62).
func Runnable(_ SchedIssue, hasChildren bool) bool {
	return !hasChildren
}

// mergedDone is what a `blocks` dependency waits for of a leaf (D62): merged, or
// done without a change (D271).
func mergedDone(is SchedIssue) bool {
	return is.Status == IssueMerged || is.Status == IssueReleased || is.Status == IssueDone
}

// releasedDone is what a `released` dependency waits for of a leaf (D191, D199):
// a release that carried it succeeded, which moves it to released, or none will,
// because its repository declares no stage, and it is merged. An issue done
// without a change (D271) has nothing to release.
func releasedDone(is SchedIssue) bool {
	return is.Status == IssueReleased || is.Status == IssueDone || (is.Status == IssueMerged && is.ReleaseNotNeeded)
}

// issueDone reports whether an issue is finished for its dependents (D62): a leaf
// once leafDone says so (merged or released), a parent once all its children that
// were not canceled are done.
func issueDone(id uuid.UUID, byID map[uuid.UUID]SchedIssue, children map[uuid.UUID][]uuid.UUID, seen map[uuid.UUID]bool, leafDone func(SchedIssue) bool) bool {
	if seen[id] {
		return false // a hierarchy loop; CheckIssueGraph keeps the store free of them
	}
	seen[id] = true
	defer delete(seen, id)
	kids := children[id]
	if len(kids) == 0 {
		return leafDone(byID[id])
	}
	for _, k := range kids {
		if byID[k].Status != IssueCanceled && !issueDone(k, byID, children, seen, leafDone) {
			return false
		}
	}
	return true
}

// PlanSchedule decides which requested issues start now (D62), and which
// requested drafts the refiner works on first (D66). An issue starts
// when it is runnable, requested (itself or through an ancestor), ready, not busy,
// and every dependency of it and of its ancestors is done, while fewer than limit
// issues are busy. Candidates go by priority, highest first, then by number.
func PlanSchedule(issues []SchedIssue, deps []Dependency, limit int) SchedulePlan {
	byID := make(map[uuid.UUID]SchedIssue, len(issues))
	children := make(map[uuid.UUID][]uuid.UUID)
	busy := 0
	for _, is := range issues {
		byID[is.ID] = is
		if is.ParentID != nil {
			children[*is.ParentID] = append(children[*is.ParentID], is.ID)
		}
		if is.Busy {
			busy++
		}
	}
	depsOf := make(map[uuid.UUID][]Dependency)
	for _, d := range deps {
		depsOf[d.IssueID] = append(depsOf[d.IssueID], d)
	}
	ancestors := func(is SchedIssue) []SchedIssue {
		var out []SchedIssue
		seen := map[uuid.UUID]bool{is.ID: true}
		for p := is.ParentID; p != nil && !seen[*p]; {
			seen[*p] = true
			parent, ok := byID[*p]
			if !ok {
				break
			}
			out = append(out, parent)
			p = parent.ParentID
		}
		return out
	}

	type candidate struct {
		SchedIssue
		refine bool
		triage bool
	}
	var candidates []candidate
	var plan SchedulePlan
	for _, is := range issues {
		if !Runnable(is, len(children[is.ID]) > 0) {
			continue
		}
		line := append([]SchedIssue{is}, ancestors(is)...)
		if !slices.ContainsFunc(line, func(x SchedIssue) bool { return x.Requested }) {
			continue
		}
		reason := ""
		switch {
		case is.Status == IssueReady && is.TriageState == TriageRunning:
			reason = "waits for triage to pick its workflow"
		case is.Status == IssueReady && is.TriageState == TriageAwaiting:
			reason = "waits for a person to confirm the workflow triage picked"
		case is.Busy || is.Status == IssueRunning || is.Status == IssueAwaitingHuman || is.Status == IssueQueued:
			continue // already under way
		case is.Status.Finished():
			continue // finished
		case is.Stopped:
			reason = "stopped; start it to run again"
		case is.PlanWaiting:
			reason = "its plan waits for a decision in the approvals inbox"
		case is.Status == IssueFailed:
			reason = "failed; retry it to run again"
		case is.Status == IssueDraft && !is.NeedsApproval:
			plan.MakeReady = append(plan.MakeReady, is) // and plan it as ready below
		case is.Status == IssueDraft && is.SpecRejected:
			reason = "spec rejected; edit the issue or start it again"
		case is.Status == IssueDraft:
			// The refiner needs no dependency done: it writes a spec, not code.
			candidates = append(candidates, candidate{SchedIssue: is, refine: true})
			continue
		case is.Status == IssueRefining && is.HasProposal:
			plan.AwaitingApproval = append(plan.AwaitingApproval, is)
			reason = "spec waits for approval"
		case is.Status == IssueRefining:
			reason = "the refiner is writing its spec"
		case is.Status != IssueReady:
			reason = fmt.Sprintf("%s; starts once its spec is approved", is.Status)
		}
		if reason == "" {
		deps:
			for _, x := range line {
				for _, d := range depsOf[x.ID] {
					// A `together` dependency never holds the start: the two issues run
					// side by side and merge as one change set (D199).
					switch d.WaitMode() {
					case DependencyTogether:
					case DependencyReleased:
						if !issueDone(d.DependsOnID, byID, children, map[uuid.UUID]bool{}, releasedDone) {
							reason = "waits for " + byID[d.DependsOnID].Key + " to be released"
							break deps
						}
					default:
						if !issueDone(d.DependsOnID, byID, children, map[uuid.UUID]bool{}, mergedDone) {
							reason = "waits for " + byID[d.DependsOnID].Key
							break deps
						}
					}
				}
			}
		}
		if reason != "" {
			plan.Waiting = append(plan.Waiting, Waiting{Key: is.Key, Reason: reason})
			continue
		}
		candidates = append(candidates, candidate{SchedIssue: is, triage: is.NeedsTriage()})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(a.Number, b.Number))
	})
	for _, c := range candidates {
		if busy >= limit {
			plan.Waiting = append(plan.Waiting, Waiting{Key: c.Key, Reason: fmt.Sprintf("no free slot (%d of %d busy)", busy, limit)})
			continue
		}
		switch {
		case c.refine:
			plan.Refine = append(plan.Refine, c.SchedIssue)
		case c.triage:
			plan.Triage = append(plan.Triage, c.SchedIssue)
		default:
			plan.Start = append(plan.Start, c.SchedIssue)
		}
		busy++
	}
	return plan
}
