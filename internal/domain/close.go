package domain

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ErrCannotClose reports an issue that cannot be completed or canceled as asked.
var ErrCannotClose = errors.New("cannot close issue")

// maxCloseReason bounds a cancel reason; it is also posted on the provider issue.
const maxCloseReason = 2000

// Finished reports whether an issue is done with: on the base branch, released,
// done without a change (D271), or dropped.
func (s IssueStatus) Finished() bool {
	return s == IssueMerged || s == IssueReleased || s == IssueDone || s == IssueCanceled
}

// CheckComplete says whether a person may complete a parent (D70): it is a
// draft or ready (parents do not run, so they stay there), it has children,
// every child is finished, and at least one was not canceled. Completing moves
// it to merged, the one way a parent gets there; a parent with only canceled
// children is canceled instead.
func CheckComplete(parent Issue, children []Issue) error {
	if parent.Status != IssueDraft && parent.Status != IssueReady {
		return fmt.Errorf("%w: %s is %s", ErrCannotClose, parent.Key, parent.Status)
	}
	if len(children) == 0 {
		return fmt.Errorf("%w: %s has no sub-issues; only a parent is completed, a leaf is merged by its change request", ErrCannotClose, parent.Key)
	}
	var open []string
	allCanceled := true
	for _, c := range children {
		if !c.Status.Finished() {
			open = append(open, c.Key+" ("+string(c.Status)+")")
		}
		if c.Status != IssueCanceled {
			allCanceled = false
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("%w: %s still has unfinished sub-issues: %s", ErrCannotClose, parent.Key, strings.Join(open, ", "))
	}
	if allCanceled {
		return fmt.Errorf("%w: every sub-issue of %s was canceled; cancel it instead", ErrCannotClose, parent.Key)
	}
	return nil
}

// IsSplitShaped says whether an issue's sub-issues are the ones Frankie writes
// when it splits an issue across repositories (D198, D203): at least two issues
// that are not bugs, each in a repository of its own. Such an issue has a fixed
// set of sub-issues, so it is completed without a person once they are finished.
func IsSplitShaped(children []Issue) bool {
	if len(children) < 2 {
		return false
	}
	seen := make(map[uuid.UUID]bool, len(children))
	for _, c := range children {
		if c.Type == IssueBug || c.RepositoryID == nil || seen[*c.RepositoryID] {
			return false
		}
		seen[*c.RepositoryID] = true
	}
	return true
}

// IsPlanWritten says whether an issue's sub-issues are the ones a planner's
// breakdown wrote (D273): every sub-issue that was not canceled came from a
// plan, and there is one. A person who added a sub-issue by hand keeps the
// completing to themselves (D70), as for any hierarchy built by hand.
func IsPlanWritten(children []Issue) bool {
	live := 0
	for _, c := range children {
		if c.Status == IssueCanceled {
			continue
		}
		if !c.Planned {
			return false
		}
		live++
	}
	return live > 0
}

// IsDelegated says whether a parent completes by itself once its sub-issues
// are finished (D203, D273): they are the ones Frankie wrote for a split
// across repositories, or the ones a planner's breakdown wrote.
func IsDelegated(children []Issue) bool {
	return IsSplitShaped(children) || IsPlanWritten(children)
}

// CheckCancel says whether a person may cancel an issue (D70): it is not
// finished, and a reason says why.
func CheckCancel(is Issue, reason string) error {
	switch r := strings.TrimSpace(reason); {
	case is.Status.Finished():
		return fmt.Errorf("%w: %s is already %s", ErrCannotClose, is.Key, is.Status)
	case r == "":
		return fmt.Errorf("%w: say why %s is canceled", ErrCannotClose, is.Key)
	case len(r) > maxCloseReason:
		return fmt.Errorf("%w: the reason is longer than %d bytes", ErrCannotClose, maxCloseReason)
	}
	return nil
}

// ToCancel picks what canceling an issue cancels (D70): the issue and every
// unfinished issue in its subtree, which is listed root first. Finished
// descendants keep their status.
func ToCancel(subtree []Issue) []Issue {
	var out []Issue
	for _, is := range subtree {
		if !is.Status.Finished() {
			out = append(out, is)
		}
	}
	return out
}
