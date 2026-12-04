package activities

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/store"
)

// OpenChangeRequest opens (or finds) the PR for the pushed branch and records it.
func (a *Activities) OpenChangeRequest(ctx context.Context, in IssueRunInput, run StartRunResult, s SessionResult) (string, error) {
	in.TrackerKey = a.trackerKey(ctx, in)
	pr, err := a.GitHub.OpenPullRequest(withProviderWaits(ctx), in.Repo, s.Branch, in.BaseBranch, in.IssueKey+": "+in.Title, PRBody(in, s, run.Findings))
	if err != nil {
		return "", err
	}
	issueID, _ := uuid.Parse(in.IssueID)
	runID, _ := uuid.Parse(run.RunID)
	head := s.CommitSHA
	if pr.Head != "" {
		head = pr.Head
	}
	if _, err := a.Store.UpsertChangeRequest(ctx, store.NewChangeRequest{IssueID: issueID, RunID: runID, Repo: in.Repo,
		Number: pr.Number, ProviderRef: pr.URL, Branch: s.Branch, HeadSHA: head}); err != nil {
		return "", err
	}
	return pr.URL, nil
}

// trackerKey is the issue's key on its tracker when that tracker numbers its
// own issues and Frankie's key took the number (D231): the scope and the
// number, upper-cased as Jira and Linear write them. The change request names
// it so their integrations link it; a lookup that fails leaves it out, since
// the change request does not depend on it.
func (a *Activities) trackerKey(ctx context.Context, in IssueRunInput) string {
	if a.Trackers == nil {
		return ""
	}
	id, err := uuid.Parse(in.IssueID)
	if err != nil {
		return ""
	}
	is, err := a.Store.GetIssue(ctx, id)
	if err != nil {
		return ""
	}
	tr, err := a.Trackers.ForProject(ctx, is.ProjectID)
	if err != nil || !tr.Capabilities().OwnKeys || tr.Scope() == "" {
		return ""
	}
	return fmt.Sprintf("%s-%d", strings.ToUpper(tr.Scope()), is.Number)
}
