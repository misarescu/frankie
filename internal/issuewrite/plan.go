package issuewrite

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// IssueReader reads issues back; *store.Store satisfies it.
type IssueReader interface {
	GetIssue(ctx context.Context, id uuid.UUID) (domain.Issue, error)
}

// WritePlan writes the items of an approved plan under the epic (D178), or the
// sub-issues of an approved split under the story (D198), through Write: each
// after its parent and its blockers, so every relation points at an issue that
// exists. The store records each issue with its item as it is written, so a
// plan whose approval stopped continues after the items already written
// (p.Written) and never writes one twice. It returns the sources' warnings, for
// relations they refused after taking an issue, and stops at the first item
// that cannot be written.
func (w *Writer) WritePlan(ctx context.Context, issues IssueReader, epic domain.Issue, p domain.PlanProposal, by string) ([]string, error) {
	split := p.Kind == domain.PlanSplit
	var order []domain.PlanItem
	var err error
	if split {
		order, err = domain.OrderSplit(p.Items, p.Edges)
	} else {
		order, err = domain.OrderPlanItems(p.Items)
	}
	if err != nil {
		return nil, fmt.Errorf("issuewrite: %w", err)
	}
	byItem := make(map[string]domain.Issue, len(order))
	for _, done := range p.Written {
		is, err := issues.GetIssue(ctx, done.IssueID)
		if err != nil {
			return nil, fmt.Errorf("issuewrite: read %s, written for %s: %w", done.Key, done.ID, err)
		}
		byItem[done.ID] = is
	}
	var warnings []string
	for _, it := range order {
		if _, done := byItem[it.ID]; done {
			continue
		}
		// Every item is one the planner proposed, however it was approved (D273).
		req := Request{ProjectID: epic.ProjectID, Type: it.Type, Title: it.Title, Body: itemBody(it), Parent: &epic,
			Labels:    []string{domain.AgentProposedLabel},
			CreatedBy: by, Plan: &store.PlanTag{EpicID: epic.ID, ItemID: it.ID}}
		if split {
			req.Body, req.Repository = splitItemBody(it, epic), strings.TrimSpace(it.Repository)
			req.Labels = append(req.Labels, splitLabels(it, epic)...)
		}
		if it.Parent != "" {
			parent := byItem[it.Parent]
			req.Parent = &parent
		}
		for _, b := range it.BlockedBy {
			blocker := byItem[b]
			req.BlockedBy = append(req.BlockedBy, blocker)
			if split {
				if req.BlockModes == nil {
					req.BlockModes = map[uuid.UUID]domain.DependencyMode{}
				}
				req.BlockModes[blocker.ID] = domain.EdgeMode(p.Edges, b, it.ID)
			}
		}
		res, err := w.Write(ctx, req)
		if err != nil {
			return warnings, fmt.Errorf("%q (%s): %w", it.Title, it.ID, err)
		}
		byItem[it.ID] = res.Issue
		if res.Warning != "" {
			warnings = append(warnings, fmt.Sprintf("%s: %s", res.Issue.Key, res.Warning))
		}
	}
	return warnings, nil
}

// itemBody is the body an item is written with: its text, then the flag the
// planner named as the `Flag: <key>` line the project reads back (D159), unless
// the text already names one.
func itemBody(it domain.PlanItem) string {
	if it.Flag == "" || it.Type == domain.IssueBug || domain.ExtractFlag(it.Body) != "" {
		return it.Body
	}
	if strings.TrimSpace(it.Body) == "" {
		return "Flag: " + it.Flag + "\n"
	}
	return strings.TrimRight(it.Body, "\n") + "\n\nFlag: " + it.Flag + "\n"
}

// splitItemBody is the text of a sub-issue: its own, the contract between its
// part and the others, and its flag, which is the story's unless the item names
// another. The `Repo:` line is added by Write, from Request.Repository.
func splitItemBody(it domain.PlanItem, story domain.Issue) string {
	it.Body = domain.SplitBody(it)
	if it.Flag == "" {
		it.Flag = story.FlagName
	}
	return itemBody(it)
}

// splitLabels carries the story's `no-flag` label to a sub-issue that has no
// flag of its own, so a story that cannot be flagged does not leave its
// sub-issues refused at start (D159).
func splitLabels(it domain.PlanItem, story domain.Issue) []string {
	if it.Flag == "" && story.FlagName == "" && slices.Contains(story.Labels, domain.LabelNoFlag) {
		return []string{domain.LabelNoFlag}
	}
	return nil
}
