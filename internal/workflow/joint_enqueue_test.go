package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// jointFixture is the run of a sub-issue that merges together with another
// (D191, D199), the gateway's, with its own issue ID.
func newJointInterpretFixture(t *testing.T, opts ...func(*interpretFixture)) *interpretFixture {
	t.Helper()
	in := testInput
	in.Joint = &activities.JointInput{StoryID: "story", Members: []string{in.IssueID, "id-gc-2"}, Position: 1,
		Partners: []activities.JointPartner{{Key: "gc-2", Repo: "acme/gateway"}}}
	return newInterpretFixture(t, append([]func(*interpretFixture){func(f *interpretFixture) { f.input = &in }}, opts...)...)
}

const otherIssue = "id-gc-2"

// D191, D199: a member of a change set across issues hands its change request
// to the set, not to its queue alone, and succeeds when the set merged.
func TestInterpretEnqueueJoint(t *testing.T) {
	f := newJointInterpretFixture(t)
	snap := defaultBuildSnapshot(t)
	snap.MergeMethod = domain.MergeRebase
	out := f.run(t, snap)
	if !out.Succeeded || !out.Merged {
		t.Fatalf("result = %+v", out)
	}
	if len(f.enqueued) != 0 || len(f.parts) != 1 {
		t.Fatalf("enqueued %+v, parts %+v; want the part handed to the set and nothing enqueued alone", f.enqueued, f.parts)
	}
	p := f.parts[0]
	if p.StepID != "merge" || p.Attempt != 1 || p.HeadSHA != "sha1" || p.Branch != testRun.Branch || p.Method != domain.MergeRebase || p.RunID != testRun.RunID ||
		p.StepRunID != "sr-merge-1" || p.WorkflowID == "" || p.Issue.Joint == nil || len(p.Issue.Joint.Members) != 2 {
		t.Errorf("part = %+v", p)
	}
	if len(p.Gates) != 1 || p.Gates[0].StepID != "checks" {
		t.Errorf("gates = %+v; want the blocking command gate the queue re-runs", p.Gates)
	}
	if !f.ended["sr-merge-1"] {
		t.Errorf("the merge step did not succeed: %v", f.ended)
	}
}

// A run that is not a member of a set is not touched by it.
func TestInterpretEnqueueWithoutAPartnerGoesToTheQueue(t *testing.T) {
	f := newInterpretFixture(t)
	if out := f.run(t, defaultBuildSnapshot(t)); !out.Merged || len(f.parts) != 0 || len(f.enqueued) != 1 {
		t.Fatalf("result %+v, parts %d, enqueued %d", out, len(f.parts), len(f.enqueued))
	}
}

// The failing member's own change goes back to the coder with the queue's
// feedback and what the set was, and is handed over again when it is fixed.
func TestInterpretJointOwnFailureSendsTheChangeBack(t *testing.T) {
	f := newJointInterpretFixture(t)
	f.joint = func(req activities.JointPartRequest) ChangeSetOutcome {
		if req.Attempt == 1 {
			return ChangeSetOutcome{Kind: QueueOutcomeConflict, Repo: req.Issue.Repo, FailedIssue: req.Issue.IssueID, Reason: "conflicts",
				Conflicts: []string{"go.mod"}, Feedback: "### go.mod\n+require x"}
		}
		return ChangeSetOutcome{Kind: activities.SetOutcomeMerged}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded || !out.Merged || len(f.parts) != 2 || f.parts[1].HeadSHA != "sha3" || f.left != 1 || strings.Join(f.loops, ",") != "merge=1" {
		t.Fatalf("result %+v, parts %+v, left %d, loops %v", out, f.parts, f.left, f.loops)
	}
	fb := f.sessions[2].Step.Feedback
	for _, s := range []string{"one part of a change set across repositories", "None of the parts was merged", "conflicts with `main` in `go.mod`", "+require x"} {
		if !strings.Contains(fb, s) {
			t.Errorf("coder feedback lacks %q:\n%s", s, fb)
		}
	}
}

// A member whose change is fine, released because the other failed before
// anything merged, takes its place in the set again without going back to the
// coder, and merges with the other's next attempt.
func TestInterpretJointOtherMembersFailureWaitsAgain(t *testing.T) {
	f := newJointInterpretFixture(t)
	f.joint = func(req activities.JointPartRequest) ChangeSetOutcome {
		if req.Attempt == 1 {
			return ChangeSetOutcome{Kind: QueueOutcomeRed, Repo: "acme/gateway", FailedIssue: otherIssue, Reason: "the checks failed"}
		}
		return ChangeSetOutcome{Kind: activities.SetOutcomeMerged}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if !out.Succeeded || !out.Merged || len(f.parts) != 2 || f.parts[0].Attempt != 1 || f.parts[1].Attempt != 2 {
		t.Fatalf("result %+v, parts %+v", out, f.parts)
	}
	if f.left != 0 || len(f.loops) != 0 || len(f.sessions) != 2 {
		t.Errorf("left %d, loops %v, sessions %d; want no trip back to the coder", f.left, f.loops, len(f.sessions))
	}
	if f.stepIDs() != "implement/1 checks/1 code-reviewer/1 review/1 open-change-request/1 merge/1 merge/2" {
		t.Errorf("steps = %s", f.stepIDs())
	}
}

// A run that is released again and again for the others' failures gives up.
func TestInterpretJointGivesUpWaitingForTheOthers(t *testing.T) {
	f := newJointInterpretFixture(t)
	f.joint = func(activities.JointPartRequest) ChangeSetOutcome {
		return ChangeSetOutcome{Kind: QueueOutcomeRed, Repo: "acme/gateway", FailedIssue: otherIssue, Reason: "the checks failed"}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if out.Succeeded || !strings.Contains(out.Reason, fmt.Sprintf("released %d times because other members failed", jointResubmitLimit+1)) || len(f.parts) != jointResubmitLimit+1 {
		t.Fatalf("result %+v, parts %d", out, len(f.parts))
	}
}

// A merge that was reverted with the set sends every merged member back, the
// one that failed and the one that had merged, each with its own branch's state.
func TestInterpretJointRevertedMemberGoesBackToTheCoder(t *testing.T) {
	for _, c := range []struct {
		name    string
		failed  string
		self    activities.MemberResult
		wantFB  []string
		wantNot string
	}{
		{"it merged and was reverted", otherIssue, activities.MemberResult{IssueID: testInput.IssueID, Reverted: true, RestoredHead: "restored1"},
			[]string{"Your part had merged when the merge in acme/gateway failed", "now at restored1"}, "What failed"},
		{"its own merge failed", testInput.IssueID, activities.MemberResult{IssueID: testInput.IssueID},
			[]string{"The merge of your change failed after other parts had merged", "What failed: refused: branch protection"}, "Your part had merged"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newJointInterpretFixture(t)
			f.joint = func(req activities.JointPartRequest) ChangeSetOutcome {
				if req.Attempt == 1 {
					return ChangeSetOutcome{Kind: activities.SetOutcomeReverted, Repo: "acme/gateway", FailedIssue: c.failed, FailedKind: QueueOutcomeRefused,
						Reason: "branch protection", Members: []activities.MemberResult{c.self}}
				}
				return ChangeSetOutcome{Kind: activities.SetOutcomeMerged}
			}
			out := f.run(t, defaultBuildSnapshot(t))
			if !out.Merged || f.left != 1 || len(f.parts) != 2 {
				t.Fatalf("result %+v, left %d, parts %d", out, f.left, len(f.parts))
			}
			fb := f.sessions[2].Step.Feedback
			for _, s := range c.wantFB {
				if !strings.Contains(fb, s) {
					t.Errorf("coder feedback lacks %q:\n%s", s, fb)
				}
			}
			if strings.Contains(fb, c.wantNot) {
				t.Errorf("coder feedback has %q:\n%s", c.wantNot, fb)
			}
		})
	}
}

// A set whose revert failed leaves a base branch with part of the change: the
// run fails, for a person.
func TestInterpretJointBrokenSetFailsTheRun(t *testing.T) {
	f := newJointInterpretFixture(t)
	f.joint = func(activities.JointPartRequest) ChangeSetOutcome {
		return ChangeSetOutcome{Kind: activities.SetOutcomeBroken, Repo: "acme/gateway", FailedIssue: otherIssue, FailedKind: QueueOutcomeRefused, Reason: "revert did not merge"}
	}
	out := f.run(t, defaultBuildSnapshot(t))
	if out.Succeeded || !strings.Contains(out.Reason, "reverting what merged failed too") || len(f.parts) != 1 || f.left != 0 {
		t.Fatalf("result %+v, parts %d", out, len(f.parts))
	}
}

// Outcomes of another run, or of an earlier execution of the step, are not this
// run's.
func TestInterpretJointIgnoresOutcomesOfOthers(t *testing.T) {
	f := newJointInterpretFixture(t)
	for _, stale := range []ChangeSetOutcome{
		{RunID: "another-run", StepID: "merge", Attempt: 1, Kind: QueueOutcomeRed, FailedIssue: testInput.IssueID},
		{RunID: testRun.RunID, StepID: "merge", Attempt: 0, Kind: QueueOutcomeRed, FailedIssue: testInput.IssueID},
		{StepID: "merge", Attempt: 1, Kind: QueueOutcomeRed, FailedIssue: testInput.IssueID}, // a set made by one run (D179)
	} {
		f.env.RegisterDelayedCallback(func() { f.env.SignalWorkflow(activities.ChangeSetOutcomeSignal, stale) }, 30*time.Minute)
	}
	if out := f.run(t, defaultBuildSnapshot(t)); !out.Merged || len(f.parts) != 1 {
		t.Fatalf("result %+v, parts %d", out, len(f.parts))
	}
}

// A part that cannot be handed over fails the run, and its step.
func TestInterpretJointHandOverFailureFailsTheRun(t *testing.T) {
	f := newJointInterpretFixture(t)
	f.partErr = fmt.Errorf("a partner was canceled")
	out := f.run(t, defaultBuildSnapshot(t))
	if out.Succeeded || !strings.Contains(out.Reason, "handing the change request over to its change set failed") || f.ended["sr-merge-1"] {
		t.Fatalf("result %+v, ended %v", out, f.ended)
	}
}
