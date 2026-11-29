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

// ExternalIssue is an issue as an issue source reports it (docs/spec/02,
// IssueSource), free of provider types (invariant 7).
type ExternalIssue struct {
	Ref    string // the source's stable reference, e.g. a GitHub issue URL; becomes source_ref
	Repo   string // repository the issue lives in, "owner/name"
	Number int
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

// NewExternalIssue is an issue the factory opens on its source, e.g. the bug a
// release that failed verification reports (D115).
type NewExternalIssue struct {
	Title  string
	Body   string
	Labels []string
}

// Validate checks the issue has a title.
func (n NewExternalIssue) Validate() error {
	if strings.TrimSpace(n.Title) == "" {
		return errors.New("a new issue needs a title")
	}
	return nil
}

// SourceIssueType reads an issue's type from its source (D60): a label or source
// type named epic, story, task or bug (any case) decides; ok is false when none does.
func SourceIssueType(e ExternalIssue) (t IssueType, ok bool) {
	for _, name := range append([]string{e.SourceType}, e.Labels...) {
		if t := IssueType(strings.ToLower(strings.TrimSpace(name))); t.Valid() {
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
