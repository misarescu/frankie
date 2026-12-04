package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// closedBy is who a cancel made by intake is recorded as.
const closedBy = "frankie-intake"

// cancelClosedDrafts cancels the drafts of a project whose provider issue was
// closed or deleted on the provider (D176). The tree lists only open issues, so
// a closed one just stops being reported; a draft the tree did not report is
// asked about with Get, at most closeBatch a pass, resuming where the last pass
// stopped so open drafts that lost their label never starve the rest. An open
// issue is left as it is (D60). Only drafts are touched: any later status has a
// run or a person behind it. A failed Get is logged and retried next pass.
func (in *Intake) cancelClosedDrafts(ctx context.Context, tr tracker.Tracker, p Project, reported []string) {
	cands, err := in.Store.ListDraftsOutsideSource(ctx, p.ID, reported)
	if err != nil {
		in.Log.Warn("list drafts outside the source", "project", p.Repo, "error", err)
		return
	}
	if len(cands) == 0 {
		return
	}
	in.mu.Lock()
	if in.cursor == nil {
		in.cursor = map[string]int{}
	}
	start := in.cursor[p.Repo] % len(cands)
	in.mu.Unlock()
	cands = append(slices.Clone(cands[start:]), cands[:start]...)
	cands = cands[:min(len(cands), closeBatch)]

	for _, is := range cands {
		reason, err := closedReason(ctx, tr, p, is)
		if err != nil {
			in.Log.Warn("read source issue of a draft", "issue", is.Key, "ref", is.SourceRef, "error", err)
			continue
		}
		if reason == "" {
			continue
		}
		canceled, err := in.Store.CancelDraftClosedAtSource(ctx, is.ID, closedBy, reason)
		if err != nil {
			in.Log.Warn("cancel a draft whose source closed", "issue", is.Key, "error", err)
			continue
		}
		if canceled {
			in.Log.Info("draft canceled: its source issue is closed", "issue", is.Key, "ref", is.SourceRef)
		}
	}
	in.mu.Lock()
	in.cursor[p.Repo] = start + len(cands)
	in.mu.Unlock()
}

// closedReason is why the draft's provider issue counts as closed, or empty
// while it is open.
func closedReason(ctx context.Context, tr tracker.Tracker, p Project, is domain.Issue) (string, error) {
	ext, err := tr.Get(ctx, is.SourceRef)
	switch {
	case errors.Is(err, domain.ErrExternalIssueGone):
		return fmt.Sprintf("deleted on %s", providerName(p, tr)), nil
	case err != nil:
		return "", err
	case ext.Open:
		return "", nil
	}
	return fmt.Sprintf("closed on %s", providerName(p, tr)), nil
}

// providerName is where the issue lives, for a message: the tracker's name for a
// tracker connection (Jira, Linear), else the primary repository's git host.
func providerName(p Project, tr tracker.Tracker) string {
	if !tracker.IsGitHost(tr.Kind()) {
		return string(tr.Kind())
	}
	if p.Provider == "" {
		return string(domain.GitProviderGitHub)
	}
	return string(p.Provider)
}

// completer is who a completion made by intake is recorded as.
const completer = "frankie"

// completeSplitStories completes the project's split stories whose sub-issues
// are all finished (D203). Frankie closes the provider issue afterwards, as for
// a story a person completed (D71).
func (in *Intake) completeSplitStories(ctx context.Context, p Project) {
	done, err := in.Store.CompleteSplitStories(ctx, p.ID, completer)
	if err != nil {
		in.Log.Warn("complete split stories", "project", p.Repo, "error", err)
		return
	}
	for _, is := range done {
		in.Log.Info("split story completed: all its sub-issues are finished", "issue", is.Key, "project", p.Repo)
	}
}
