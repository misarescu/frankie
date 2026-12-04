package domain

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// D228: a person reverts the one change request a merged issue merged
// through the queue; anything else is refused with the reason.
func TestCheckRevert(t *testing.T) {
	set := uuid.New()
	merged := ChangeRequest{ID: uuid.New(), Number: 201, Status: string(ChangeRequestMerged), MergeSHA: "abc123"}
	closed := ChangeRequest{ID: uuid.New(), Number: 200, Status: string(ChangeRequestClosed)}
	revert := ChangeRequest{ID: uuid.New(), Number: 202, Status: string(ChangeRequestOpen), RevertOf: &merged.ID}
	issue := func(s IssueStatus) Issue { return Issue{Key: "gc-109", Status: s} }
	for _, tc := range []struct {
		name   string
		issue  Issue
		crs    []ChangeRequest
		reason string
		want   *ChangeRequest
		err    string
	}{
		{name: "merged", issue: issue(IssueMerged), crs: []ChangeRequest{closed, merged}, reason: "breaks search", want: &merged},
		{name: "released", issue: issue(IssueReleased), crs: []ChangeRequest{merged}, reason: "breaks search", want: &merged},
		{name: "a revert that did not merge yet is tried again", issue: issue(IssueMerged), crs: []ChangeRequest{merged, revert}, reason: "x", want: &merged},
		{name: "no reason", issue: issue(IssueMerged), crs: []ChangeRequest{merged}, reason: "  ", err: "say why"},
		{name: "not merged", issue: issue(IssueRunning), crs: []ChangeRequest{merged}, reason: "x", err: "it is running"},
		{name: "nothing merged", issue: issue(IssueMerged), crs: []ChangeRequest{closed}, reason: "x", err: "none of its change requests merged"},
		{name: "reverted already", issue: issue(IssueMerged), crs: []ChangeRequest{{Number: 201, Status: string(ChangeRequestReverted)}}, reason: "x", err: "#201 was reverted already"},
		{name: "two merged", issue: issue(IssueMerged), crs: []ChangeRequest{merged, {Number: 203, Status: string(ChangeRequestMerged), MergeSHA: "d"}}, reason: "x", err: "2 of its change requests merged"},
		{name: "change set", issue: issue(IssueMerged), crs: []ChangeRequest{{Number: 201, Status: string(ChangeRequestMerged), MergeSHA: "a", ChangeSetID: &set}}, reason: "x", err: "change set"},
		{name: "merged by hand", issue: issue(IssueMerged), crs: []ChangeRequest{{Number: 201, Status: string(ChangeRequestMerged)}}, reason: "x", err: "merged on the git host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CheckRevert(tc.issue, tc.crs, tc.reason)
			if tc.want != nil {
				if err != nil || got.ID != tc.want.ID {
					t.Fatalf("got %+v, %v; want #%d", got, err, tc.want.Number)
				}
				return
			}
			if !errors.Is(err, ErrCannotRevert) || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err %v, want ErrCannotRevert with %q", err, tc.err)
			}
		})
	}
}
