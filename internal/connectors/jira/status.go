package jira

import (
	"context"
	"fmt"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// canceledComment is written when an issue is canceled by completing it,
// because its workflow has no canceled status.
const canceledComment = "Canceled in Frankie"

type transition struct {
	ID string `json:"id"`
	To struct {
		Name           string `json:"name"`
		StatusCategory struct {
			Key string `json:"key"`
		} `json:"statusCategory"`
	} `json:"to"`
}

// cancelLike reports a status name that means "not done, dropped".
func cancelLike(name string) bool {
	n := strings.ToLower(name)
	for _, w := range []string{"cancel", "won't", "wont", "will not", "reject", "declin", "duplicate", "invalid", "obsolete"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// cancelName reports the status names D233 (3) accepts for a cancel.
func cancelName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "canceled", "cancelled", "won't do", "won't fix", "wont do", "wont fix", "won’t do", "won’t fix":
		return true
	}
	return false
}

var _ tracker.StatusNamer = (*Tracker)(nil)

// WithStatusNames returns a tracker moving issues to the named statuses: names
// for running, merged (also written for released) and canceled, as
// Options.Statuses does for every project (D233 (3), D241). A status without a
// name keeps the connector's name for it, else the status category's choice.
func (t *Tracker) WithStatusNames(names map[domain.IssueStatus]string) tracker.Tracker {
	own := make(map[string]string, len(t.statuses)+len(names)+1)
	for status, name := range t.statuses {
		own[status] = name
	}
	for status, name := range names {
		if name != "" {
			own[string(status)] = name
		}
	}
	if name := names[domain.IssueMerged]; name != "" {
		own[string(domain.IssueReleased)] = name
	}
	return &Tracker{c: t.c, project: t.project, statuses: own}
}

// UpdateStatus writes a Frankie status back (D233 (3)): running moves the
// issue to the first status of the In Progress category, merged and released
// to the first Done status that does not mean canceled, canceled to a status
// named Canceled or Won't do, else to Done with a comment. An issue already in
// the target category is left alone, and every other status changes nothing.
// A status named for the write in Options.Statuses wins.
func (t *Tracker) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	var want string // the target category
	switch status {
	case domain.IssueRunning:
		want = "indeterminate"
	case domain.IssueMerged, domain.IssueReleased, domain.IssueCanceled:
		want = "done"
	default:
		return nil
	}
	id, err := idOf(ref)
	if err != nil {
		return err
	}
	var cur struct {
		Fields struct {
			Status struct {
				StatusCategory struct {
					Key string `json:"key"`
				} `json:"statusCategory"`
			} `json:"status"`
		} `json:"fields"`
	}
	if err := t.c.do(ctx, "GET", "/rest/api/3/issue/"+id+"?fields=status", nil, &cur); err != nil {
		if isStatus(err, 404, 410) {
			return fmt.Errorf("jira: %s: %w", ref, domain.ErrExternalIssueGone)
		}
		return err
	}
	have := cur.Fields.Status.StatusCategory.Key
	if have == want || (want == "indeterminate" && have == "done") {
		return nil
	}
	var ts struct {
		Transitions []transition `json:"transitions"`
	}
	if err := t.c.do(ctx, "GET", "/rest/api/3/issue/"+id+"/transitions", nil, &ts); err != nil {
		return fmt.Errorf("jira: transitions of %s: %w", ref, err)
	}
	tr, commentCancel, err := t.pickTransition(status, want, ts.Transitions)
	if err != nil {
		return fmt.Errorf("jira: %s: %w", ref, err)
	}
	if err := t.c.do(ctx, "POST", "/rest/api/3/issue/"+id+"/transitions", map[string]any{"transition": map[string]string{"id": tr.ID}}, nil); err != nil {
		return fmt.Errorf("jira: move %s to %s: %w", ref, tr.To.Name, err)
	}
	if commentCancel {
		return t.Comment(ctx, ref, canceledComment)
	}
	return nil
}

// pickTransition chooses the transition for status among those available;
// commentCancel is true when a cancel had to complete the issue.
func (t *Tracker) pickTransition(status domain.IssueStatus, want string, ts []transition) (tr transition, commentCancel bool, err error) {
	if name := t.statuses[string(status)]; name != "" {
		for _, c := range ts {
			if strings.EqualFold(c.To.Name, name) {
				return c, false, nil
			}
		}
		return transition{}, false, fmt.Errorf("no transition to the status %q named for %s", name, status)
	}
	var inCategory []transition
	for _, c := range ts {
		if c.To.StatusCategory.Key == want {
			inCategory = append(inCategory, c)
		}
	}
	switch status {
	case domain.IssueRunning:
		if len(inCategory) > 0 {
			return inCategory[0], false, nil
		}
	case domain.IssueMerged, domain.IssueReleased:
		for _, c := range inCategory {
			if !cancelLike(c.To.Name) {
				return c, false, nil
			}
		}
	case domain.IssueCanceled:
		for _, c := range inCategory {
			if cancelName(c.To.Name) {
				return c, false, nil
			}
		}
		for _, c := range inCategory {
			if !cancelLike(c.To.Name) {
				return c, true, nil
			}
		}
	}
	return transition{}, false, fmt.Errorf("no transition to the %s category for %s", want, status)
}
