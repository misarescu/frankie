package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrExternalIssueGone reports an issue the source no longer has (deleted, or
// moved where the factory cannot read it).
var ErrExternalIssueGone = errors.New("external issue gone")

// ErrBodyUpdateUnsupported reports a source that cannot write an issue's body
// (Bitbucket, D153).
var ErrBodyUpdateUnsupported = errors.New("the issue source cannot update an issue's text")

// ErrIssueChanged is what errors.Is matches on an *IssueChangedError.
var ErrIssueChanged = errors.New("the issue changed on its source")

// IssueChangedError rejects a body update because the issue changed on its
// source after the caller read it (D153); Newer is the issue as it is now.
type IssueChangedError struct {
	Newer ExternalIssue
}

func (e *IssueChangedError) Error() string {
	return fmt.Sprintf("%s: %s changed at %s", ErrIssueChanged, e.Newer.Ref, e.Newer.UpdatedAt.Format(time.RFC3339))
}

// Is makes errors.Is(err, ErrIssueChanged) true.
func (e *IssueChangedError) Is(target error) bool { return target == ErrIssueChanged }

// ExternalIssue is an issue as its tracker reports it (docs/spec/02, D230),
// free of provider types (invariant 7).
type ExternalIssue struct {
	// Ref is the tracker's stable reference and becomes source_ref: a git
	// host's issue URL, or "<kind>:<id>" on Jira and Linear, whose keys change
	// when an issue moves (D230).
	Ref string
	// Scope is where the issue lives on its tracker: the repository full name
	// ("owner/name") on a git host, the project key on Jira, the team key on
	// Linear (D213).
	Scope string
	// Number is the tracker's number of the issue: the git host's issue number,
	// or the numeric part of a Jira or Linear key ("FL-12" is 12).
	Number int
	// Key is the tracker's own key ("FL-12"); empty on git hosts.
	Key string
	// URL is the issue's page for people; empty means Ref is that page.
	URL    string
	Title  string
	Body   string
	Author string
	Labels []string
	// SourceType is the source's own issue type (e.g. a GitHub issue type), if any.
	SourceType string
	Open       bool
	// UpdatedAt is when the source last changed the issue (zero when unknown);
	// a body update is conditional on it (D153).
	UpdatedAt time.Time
	// SubIssues counts the issue's sub-issues, open or closed; OpenBlockers counts
	// the open issues it is blocked by. Zero means there is nothing to fetch.
	SubIssues    int
	OpenBlockers int
}

// ErrIssueRelationUnsupported reports a parent or blockers the issue's source
// cannot write or read back (D174): GitLab project issues have no sub-issues and
// intake cannot read their blockers, Bitbucket has neither.
var ErrIssueRelationUnsupported = errors.New("the issue source cannot keep this relation")

// PartialIssueError reports an issue the source created whose parent or blockers
// it then refused. The issue exists; Err says which relation failed (D174).
type PartialIssueError struct {
	Issue ExternalIssue
	Err   error
}

func (e *PartialIssueError) Error() string {
	return fmt.Sprintf("issue %s was created, but its relations were not written: %v", e.Issue.Ref, e.Err)
}

// Unwrap returns the relation error.
func (e *PartialIssueError) Unwrap() error { return e.Err }

// NewExternalIssue is an issue the factory opens on its source, e.g. the bug a
// release that failed verification reports (D115), or one a person writes from
// the board (D174).
type NewExternalIssue struct {
	Title  string
	Body   string
	Labels []string
	// Type is written as a type label, which intake reads back (D60); empty
	// writes none.
	Type IssueType
	// ParentRef is the source ref of the issue this one is a sub-issue of, in
	// the same scope; empty for a root.
	ParentRef string
	// BlockedBy are the source refs of the issues this one waits for, in the
	// same scope.
	BlockedBy []string
}

// Validate checks the issue has a title, a known type if any, and relations that
// are distinct: any issue may have a parent, whatever its type (D214), and no
// blocker repeats.
func (n NewExternalIssue) Validate() error {
	if strings.TrimSpace(n.Title) == "" {
		return errors.New("a new issue needs a title")
	}
	if n.Type != "" && !n.Type.Valid() {
		return fmt.Errorf("unknown issue type %q", n.Type)
	}
	seen := map[string]bool{}
	for _, ref := range n.BlockedBy {
		if strings.TrimSpace(ref) == "" || seen[ref] {
			return errors.New("blockers must be distinct issue refs")
		}
		seen[ref] = true
	}
	return nil
}

// HasRelations reports whether the issue names a parent or blockers.
func (n NewExternalIssue) HasRelations() bool { return n.ParentRef != "" || len(n.BlockedBy) > 0 }

// WithTypeLabel returns the labels to write: Labels plus the type's name when a
// type is set and no label already names it (any case). SourceIssueType reads it back.
func (n NewExternalIssue) WithTypeLabel() []string {
	out := append([]string{}, n.Labels...)
	if n.Type == "" || n.Type == IssueGeneric {
		return out
	}
	for _, l := range out {
		if strings.EqualFold(strings.TrimSpace(l), string(n.Type)) {
			return out
		}
	}
	return append(out, string(n.Type))
}

// SourceIssueType reads an issue's type from its source (D60): a label or source
// type named epic, story, task or bug (any case) decides; ok is false when none does.
func SourceIssueType(e ExternalIssue) (t IssueType, ok bool) {
	for _, name := range append([]string{e.SourceType}, e.Labels...) {
		// The generic type is no level name: a label or tracker type called
		// "issue" says nothing (D214).
		if t := IssueType(strings.ToLower(strings.TrimSpace(name))); t.Valid() && t != IssueGeneric {
			return t, true
		}
	}
	return "", false
}

// InferIssueType is the type of an issue its source does not type (D60), from
// its place in the tree: an issue with grandchildren is an epic, one with
// children a story, any other a task.
func InferIssueType(hasChildren, hasGrandchildren bool) IssueType {
	switch {
	case hasGrandchildren:
		return IssueEpic
	case hasChildren:
		return IssueStory
	}
	return IssueTask
}
