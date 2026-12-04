package domain

import (
	"errors"
	"fmt"
	"strings"
)

// ErrCannotRevert: an issue has no merge a person can revert from Frankie (D228).
var ErrCannotRevert = errors.New("cannot revert")

// CheckRevert picks the change request a person's revert of a merged issue
// takes back out (D228), given the issue's change requests and why it is
// reverted: the one change request of the issue that merged through the merge
// queue, which records its merge commit, and was not reverted already. A merge
// with a change set across repositories is taken back out by its set (D179),
// not by a person, and a merge made on the git host records no merge commit.
func CheckRevert(is Issue, crs []ChangeRequest, reason string) (ChangeRequest, error) {
	if strings.TrimSpace(reason) == "" {
		return ChangeRequest{}, fmt.Errorf("%w %s: say why it is reverted", ErrCannotRevert, is.Key)
	}
	if is.Status != IssueMerged && is.Status != IssueReleased {
		return ChangeRequest{}, fmt.Errorf("%w %s: it is %s; only a merged or released issue is reverted", ErrCannotRevert, is.Key, is.Status)
	}
	var merged []ChangeRequest
	for _, cr := range crs {
		if cr.RevertOf != nil {
			continue
		}
		switch cr.Status {
		case string(ChangeRequestReverted):
			return ChangeRequest{}, fmt.Errorf("%w %s: change request #%d was reverted already", ErrCannotRevert, is.Key, cr.Number)
		case string(ChangeRequestMerged):
			merged = append(merged, cr)
		}
	}
	switch len(merged) {
	case 0:
		return ChangeRequest{}, fmt.Errorf("%w %s: none of its change requests merged", ErrCannotRevert, is.Key)
	case 1:
	default:
		return ChangeRequest{}, fmt.Errorf("%w %s: %d of its change requests merged; revert them on the git host", ErrCannotRevert, is.Key, len(merged))
	}
	cr := merged[0]
	switch {
	case cr.ChangeSetID != nil:
		return ChangeRequest{}, fmt.Errorf("%w %s: change request #%d merged with a change set across repositories; revert its members on the git host", ErrCannotRevert, is.Key, cr.Number)
	case cr.MergeSHA == "":
		return ChangeRequest{}, fmt.Errorf("%w %s: change request #%d was merged on the git host, and Frankie does not know its merge commit", ErrCannotRevert, is.Key, cr.Number)
	}
	return cr, nil
}

// RevertRunVersion is the workflow version a person's revert records on its
// run of the issue (D228).
const RevertRunVersion = "revert@1"
