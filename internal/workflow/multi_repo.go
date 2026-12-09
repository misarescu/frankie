package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"go.temporal.io/sdk/workflow"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/guard"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// repoRun is one repository of an issue across several (M15, D175): what the
// run has done in it. The interpreter keeps them in the order of
// IssueRunInput.Repos, the project's declared order, and indexes them; it
// never ranges over a map, so execution stays deterministic.
type repoRun struct {
	ref activities.RepoRef
	// dir is the repository's directory in the agent's workspace.
	dir string
	// baseSHA is the base commit the run started from, from the snapshot.
	baseSHA string
	// protected are the paths a change to this repository is judged by.
	protected []string
	// head is the commit of the issue's agent branch after the last agent
	// step that pushed to it, "" while the repository is unchanged.
	head string
	// changeRequest is the repository's change request URL, "" until opened.
	changeRequest string
	// merged is set when the merge queue merged the change request.
	merged bool
	// pushed is the commit range each agent step's last execution pushed here, by step ID.
	pushed map[string][2]string
}

// changed reports whether the run has pushed to the repository.
func (r *repoRun) changed() bool { return r.head != "" }

// pending reports whether the repository has a change the merge queue has not
// merged: what gates, the protected-change check, approvals and reviewers
// still look at. One that merged is done, whatever a later loop back does to
// the others; a push to it after the merge makes it pending again.
func (r *repoRun) pending() bool { return r.head != "" && !r.merged }

// startFrom is where the next range pushed here starts: the head so far, else
// the base commit.
func (r *repoRun) startFrom() string { return cmp.Or(r.head, r.baseSHA, r.ref.BaseBranch) }

// setupRepos makes the run one across several repositories when the issue has
// several, in runs recorded since then (D175). A run without them works on its
// one repository as it always did.
func (it *interpreter) setupRepos(ctx workflow.Context) {
	repos := it.in.Issue.Repos
	if len(repos) < 2 || workflow.GetVersion(ctx, "multi-repo", workflow.DefaultVersion, 1) < 1 {
		return
	}
	dirs := activities.RepoDirs(repos)
	for i, ref := range repos {
		r := &repoRun{ref: ref, dir: dirs[i], pushed: map[string][2]string{}}
		if ref.FullName == it.in.Issue.Repo {
			r.baseSHA = it.in.Snapshot.BaseSHA
		}
		if m, ok := it.in.Snapshot.MemberFor(ref.FullName); ok {
			r.baseSHA, r.protected = m.BaseSHA, m.ProtectedPaths
		}
		if len(r.protected) == 0 {
			r.protected = it.in.Snapshot.ProtectedPaths
		}
		if len(r.protected) == 0 {
			r.protected = config.DefaultProtectedPaths
		}
		it.repos = append(it.repos, r)
	}
}

// multi reports whether the run works across several repositories.
func (it *interpreter) multi() bool { return len(it.repos) > 0 }

// issueFor is the issue as one repository's Activities see it: a single
// repository, so they need not know of the others.
func (it *interpreter) issueFor(r *repoRun) activities.IssueRunInput {
	return it.in.Issue.ForRepo(r.ref)
}

// anyChanged reports whether the run has pushed to any repository.
func (it *interpreter) anyChanged() bool {
	for _, r := range it.repos {
		if r.changed() {
			return true
		}
	}
	return false
}

// anyPending reports whether any repository has a change not merged yet.
func (it *interpreter) anyPending() bool {
	for _, r := range it.repos {
		if r.pending() {
			return true
		}
	}
	return false
}

// mergedRepos marks, in the order of IssueRunInput.Repos, the repositories whose
// change request merged, for a reviewer to leave their diffs out. Nil while none.
func (it *interpreter) mergedRepos() []bool {
	var merged []bool
	for i, r := range it.repos {
		if r.merged {
			if merged == nil {
				merged = make([]bool, len(it.repos))
			}
			merged[i] = true
		}
	}
	return merged
}

// pushedAny reports whether the session pushed, or ended on earlier work, in
// any repository.
func pushedAny(s activities.SessionResult) bool {
	if s.Pushed {
		return true
	}
	for _, r := range s.Repos {
		if r.Pushed {
			return true
		}
	}
	return false
}

// heads are the run's pushes so far, one per repository, for a session to tell
// a retried run's work from this run's.
func (it *interpreter) heads() []string {
	heads := make([]string, len(it.repos))
	for i, r := range it.repos {
		heads[i] = r.head
	}
	return heads
}

// recordPushes notes where an agent step's session pushed, per repository. A
// repository whose change request merged and is pushed to again is a new
// change that needs its own change request.
func (it *interpreter) recordPushes(stepID string, session activities.SessionResult) {
	for i, r := range it.repos {
		r.pushed[stepID] = [2]string{}
		if i >= len(session.Repos) || !session.Repos[i].Pushed {
			continue
		}
		r.pushed[stepID] = [2]string{r.startFrom(), session.Repos[i].CommitSHA}
		it.lastPush = stepID
		r.head = session.Repos[i].CommitSHA
		if r.merged {
			r.merged, r.changeRequest = false, ""
		}
	}
	it.syncPrimaryChangeRequest()
}

// syncPrimaryChangeRequest keeps changeRequest, which the single-repository
// steps (the preview gate) read, the primary's.
func (it *interpreter) syncPrimaryChangeRequest() {
	it.changeRequest = it.repos[it.in.Issue.PrimaryIndex()].changeRequest
}

// changeRequestURLs are the run's change requests, in the project's order.
func (it *interpreter) changeRequestURLs() []string {
	var urls []string
	for _, r := range it.repos {
		if r.changeRequest != "" {
			urls = append(urls, r.changeRequest)
		}
	}
	return urls
}

// reviewURL is the change request a person's decision is asked about: the
// primary's, else the first. The others are in the reason.
func (it *interpreter) reviewURL() string {
	if it.changeRequest != "" || !it.multi() {
		return it.changeRequest
	}
	urls := it.changeRequestURLs()
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// pendingURL is reviewURL for a decision asked while the run goes on: a change
// request that merged is not asked about.
func (it *interpreter) pendingURL() string {
	if !it.multi() {
		return it.changeRequest
	}
	if p := it.repos[it.in.Issue.PrimaryIndex()]; p.changeRequest != "" && !p.merged {
		return p.changeRequest
	}
	for _, r := range it.repos {
		if r.changeRequest != "" && !r.merged {
			return r.changeRequest
		}
	}
	return it.reviewURL()
}

// withChangeRequests lists the run's change requests under a reason a person
// reads, when there is more than one.
func (it *interpreter) withChangeRequests(reason string) string {
	if !it.multi() {
		return reason
	}
	var b strings.Builder
	for _, r := range it.repos {
		if r.changeRequest != "" && !r.merged {
			fmt.Fprintf(&b, "\n- %s: %s", r.ref.FullName, r.changeRequest)
		}
	}
	if b.Len() == 0 {
		return reason
	}
	return reason + "\n\nChange requests:" + b.String()
}

// gateRepos are the repositories a command gate checks: the changed ones that
// have not merged, each at its own head. A gate that expects failure judges the
// test the last step that pushed wrote (D95), so it checks only the
// repositories that step pushed to: a command failing in another repository
// proves nothing about the bug.
func (it *interpreter) gateRepos(expectFail bool) []activities.GateRepo {
	var out []activities.GateRepo
	for _, r := range it.repos {
		if r.pending() && (!expectFail || it.lastPush == "" || r.pushed[it.lastPush] != ([2]string{})) {
			out = append(out, activities.GateRepo{Repo: r.ref.FullName, BaseBranch: r.ref.BaseBranch, Branch: it.run.Branch, CommitSHA: r.head})
		}
	}
	if len(out) == 0 && expectFail {
		return it.gateRepos(false)
	}
	return out
}

// primaryOnly keeps the primary repository among the repositories a gate checks.
func (it *interpreter) primaryOnly(repos []activities.GateRepo) []activities.GateRepo {
	return slices.DeleteFunc(slices.Clone(repos), func(r activities.GateRepo) bool { return r.Repo != it.in.Issue.Repo })
}

// guardRepos are the changed, unmerged repositories as the protected-change check
// judges them, each against its own patterns and its own base commit.
func (it *interpreter) guardRepos() []activities.GuardRepo {
	var out []activities.GuardRepo
	for _, r := range it.repos {
		if r.pending() {
			out = append(out, activities.GuardRepo{Repo: r.ref.FullName, BaseSHA: cmp.Or(r.baseSHA, r.ref.BaseBranch), HeadSHA: r.head, Patterns: r.protected})
		}
	}
	return out
}

// preserveRepos are the ranges the kept step pushed, per repository.
func (it *interpreter) preserveRepos(step string) []activities.PreserveRepo {
	var out []activities.PreserveRepo
	for _, r := range it.repos {
		if rng := r.pushed[step]; rng != ([2]string{}) {
			out = append(out, activities.PreserveRepo{Repo: r.ref.FullName, From: rng[0], To: rng[1], Head: r.head})
		}
	}
	return out
}

// openChangeRequests opens a change request in each changed repository that has
// none open (D22: the same branch name in each), recording each URL; the
// primary's is the run's.
func (it *interpreter) openChangeRequests(ctx workflow.Context) error {
	for _, r := range it.repos {
		if !r.changed() || r.merged {
			continue
		}
		s := activities.SessionResult{Status: "succeeded", Branch: it.run.Branch, CommitSHA: r.head, Pushed: true, Result: it.session.Result}
		var url string
		err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.OpenChangeRequest, it.issueFor(r), it.run, s).Get(ctx, &url)
		if err != nil {
			return fmt.Errorf("%s: %w", r.ref.FullName, err)
		}
		r.changeRequest = url
	}
	it.syncPrimaryChangeRequest()
	return nil
}

// enqueueRepos puts the run's change requests on their repositories' merge
// queues. Two or more merge as one change set (D165, D179, enqueueSet); a single
// one, left when the others merged earlier, goes alone, after the one before it
// merged, in the project's declared order (D175). A change request that merged
// stays merged when a later one sends the change back, so only what is left is
// enqueued again.
func (it *interpreter) enqueueRepos(ctx workflow.Context, pc int, s config.Step) (int, string) {
	var open []int
	for i, r := range it.repos {
		if r.changeRequest != "" && !r.merged {
			open = append(open, i)
		}
	}
	if len(open) >= 2 && workflow.GetVersion(ctx, "change-sets", workflow.DefaultVersion, 1) >= 1 {
		return it.enqueueSet(ctx, pc, s, open)
	}
	pending := false
	for i, r := range it.repos {
		if r.changeRequest == "" || r.merged {
			continue
		}
		pending = true
		id := s.ID + "/" + r.dir
		stepRunID, err := it.startStep(ctx, id, domain.StepAction)
		if err != nil {
			return 0, err.Error()
		}
		attempt := it.attempts[id]
		err = workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, shortOptions), it.a.EnqueueChangeRequest, activities.EnqueueRequest{
			Issue: it.issueFor(r), RunID: it.run.RunID, StepRunID: stepRunID, WorkflowID: workflow.GetInfo(ctx).WorkflowExecution.ID,
			StepID: id, Attempt: attempt, Branch: it.run.Branch, HeadSHA: r.head,
			Gates: it.queueGates(ctx), Method: cmp.Or(it.in.Snapshot.MergeMethod, domain.MergeSquash),
			CILogs: it.in.Snapshot.CILogs, BatchSize: it.in.Snapshot.MergeBatchSize, BatchWait: it.in.Snapshot.MergeBatchWait,
		}).Get(ctx, nil)
		if err != nil {
			it.finishStep(ctx, stepRunID, false)
			return 0, fmt.Sprintf("enqueueing the change request in %s failed: %s", r.ref.FullName, err)
		}
		out, why := it.awaitQueue(ctx, id, attempt)
		it.finishStep(ctx, stepRunID, why == "" && out.Merged())
		switch {
		case why != "":
			return 0, why
		case out.Merged():
			it.repos[i].merged = true
			continue
		}
		failed := fmt.Sprintf("merge queue of %s: %s: %s", r.ref.FullName, out.Kind, out.Reason)
		if (out.Kind != QueueOutcomeConflict && out.Kind != QueueOutcomeRed) ||
			workflow.GetVersion(ctx, "merge-queue-loop", workflow.DefaultVersion, 1) < 1 {
			return 0, failed
		}
		feedback := fmt.Sprintf("This concerns the repository in the `%s` directory (%s).\n\n%s", r.dir, r.ref.FullName, queueFeedback(r.ref.BaseBranch, out))
		return it.loopBack(ctx, s, failed, feedback, true)
	}
	if !pending {
		return 0, "no change request was opened to enqueue"
	}
	it.merged = true
	return pc + 1, ""
}

// protectedReason is what a person is asked when a change needs one, with the
// change requests it concerns. A change that touches the Verify feature map
// from an issue that is not one of the map's own issues (D283) says so
// explicitly: the map is written only by those issues (D286).
func (it *interpreter) protectedReason(report guard.Report) string {
	reason := it.withChangeRequests(report.Reason())
	if msg := it.verifyMapReason(report); msg != "" {
		reason += "\n\n" + msg
	}
	return reason
}

// verifyMapReason names the map's rule when a change touches `.factory/verify/`
// and the issue carries neither `verify-map` nor `verify-maintain` (D283,
// D286). It is empty when the issue is one of the map's own issues, or the
// change does not touch the map.
func (it *interpreter) verifyMapReason(report guard.Report) string {
	if !touchesVerifyMap(report) {
		return ""
	}
	for _, l := range it.in.Issue.Labels {
		if strings.EqualFold(l, domain.LabelVerifyMap) || strings.EqualFold(l, domain.LabelVerifyMaintain) {
			return ""
		}
	}
	return "This change touches the Verify feature map (`" + config.VerifyMapDir + "/`), which is written only by the `" + domain.LabelVerifyMap + "` and `" + domain.LabelVerifyMaintain + "` issues (D283). Approve it only if this issue may edit the map; otherwise request changes and remove it."
}

// touchesVerifyMap reports whether the change includes a file under the
// feature map directory, in any repository of the run.
func touchesVerifyMap(report guard.Report) bool {
	prefix := config.VerifyMapDir + "/"
	for _, p := range report.Protected {
		if p.Path == config.VerifyMapDir || strings.HasPrefix(p.Path, prefix) || strings.Contains(p.Path, "/"+prefix) {
			return true
		}
	}
	return false
}
