package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrNotADraft reports a backlog action asked of an issue that is no longer a
// draft (D227): the backlog acts on drafts only.
var ErrNotADraft = errors.New("not a draft")

// ArchiveReason is the reason an archived draft is canceled with (D227); it
// goes on the provider issue as it closes (D71).
const ArchiveReason = "Archived from the backlog."

// CheckDraft says whether a backlog action may change an issue (D227): marking
// it ready, archiving it, or merging it with its duplicates.
func CheckDraft(is Issue) error {
	if is.Status != IssueDraft {
		return fmt.Errorf("%w: %s is %s", ErrNotADraft, is.Key, is.Status)
	}
	return nil
}

// Duplicates picks what merging drafts keeps (D227): the oldest, by its
// number, stays; the others are its duplicates. They must be at least two
// drafts of one project.
func Duplicates(drafts []Issue) (kept Issue, dups []Issue, err error) {
	if len(drafts) < 2 {
		return Issue{}, nil, fmt.Errorf("%w: pick at least two drafts to merge", ErrNotADraft)
	}
	for _, d := range drafts {
		if err := CheckDraft(d); err != nil {
			return Issue{}, nil, err
		}
		if d.ProjectID != drafts[0].ProjectID {
			return Issue{}, nil, fmt.Errorf("%w: %s and %s are in different projects", ErrNotADraft, drafts[0].Key, d.Key)
		}
	}
	sorted := slices.Clone(drafts)
	slices.SortFunc(sorted, func(a, b Issue) int { return a.Number - b.Number })
	sorted = slices.CompactFunc(sorted, func(a, b Issue) bool { return a.ID == b.ID })
	if len(sorted) < 2 {
		return Issue{}, nil, fmt.Errorf("%w: pick at least two drafts to merge", ErrNotADraft)
	}
	return sorted[0], sorted[1:], nil
}

// DuplicateReason is the reason a duplicate is canceled with (D227).
func DuplicateReason(kept Issue) string {
	return fmt.Sprintf("Duplicate of %s (%s), merged from the backlog.", kept.Key, kept.Title)
}

// DuplicatesComment is what the kept issue is told (D227): which drafts were
// merged into it, with their text, so nothing they said is lost.
func DuplicatesComment(dups []Issue) string {
	var b strings.Builder
	b.WriteString("Frankie merged these duplicates into this issue from the backlog:\n")
	for _, d := range dups {
		fmt.Fprintf(&b, "\n### %s: %s\n", d.Key, d.Title)
		if spec := strings.TrimSpace(d.Spec); spec != "" {
			fmt.Fprintf(&b, "\n%s\n", spec)
		}
	}
	return b.String()
}
