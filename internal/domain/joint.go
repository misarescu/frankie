package domain

import (
	"slices"

	"github.com/google/uuid"
)

// JointMember is one sub-issue of a change set across issues (D199): the
// issue, the repository its change is made in and where that repository comes
// in the project's merge order (D172).
type JointMember struct {
	IssueID  uuid.UUID
	Key      string
	Repo     string
	Position int
}

// JointGroup is the sub-issues of one story that are joined by `together`
// dependencies, transitively: their change requests form one change set that
// merges as one (D191, D179, D199). Members are in the order they merge in.
type JointGroup struct {
	StoryID uuid.UUID
	Members []JointMember
}

// TogetherComponent returns the issues joined to from by `together`
// dependencies, from included, in a stable order (sorted by ID). The edges
// count in both directions: A together with B puts both in one set whichever
// waits for which. An issue with no such edge is alone.
func TogetherComponent(from uuid.UUID, deps []Dependency) []uuid.UUID {
	seen := map[uuid.UUID]bool{from: true}
	out := []uuid.UUID{from}
	for grown := true; grown; {
		grown = false
		for _, d := range deps {
			if d.WaitMode() != DependencyTogether {
				continue
			}
			switch {
			case seen[d.IssueID] && !seen[d.DependsOnID]:
				seen[d.DependsOnID] = true
				out = append(out, d.DependsOnID)
				grown = true
			case seen[d.DependsOnID] && !seen[d.IssueID]:
				seen[d.IssueID] = true
				out = append(out, d.IssueID)
				grown = true
			}
		}
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return out
}

// ReleasedDependency is what an issue that waits for another one's release
// (`released`, D191) is told about it: the version it is released as, to move
// to. Version is empty when no version was made, as for a repository that has
// no release agent or no stages (D199); SHA is then the commit its merge made.
type ReleasedDependency struct {
	Key     string
	Title   string
	Repo    string
	Version string
	SHA     string
}
