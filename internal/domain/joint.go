package domain

import (
	"fmt"
	"slices"
	"strings"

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

// WaitEdge says Waiter waits for Blocker the way Mode says (D199). Nodes are
// issue IDs or the IDs of a split's items.
type WaitEdge struct {
	Waiter, Blocker string
	Mode            DependencyMode
}

// JointDeadlock finds a wait that can never end among sub-issues of one story
// (D199). The members of a together-group merge as one, so none merges before
// all can: contract each group to one node, and a `blocks` or `released` edge
// then makes the group wait for the group of its blocker. A cycle among the
// groups, or an edge between two members of one group, is a deadlock: every
// group on it waits for a merge or a release that needs the next one to merge
// first. It returns the groups on the first cycle found, each as its members
// (sorted), or nil. With only set, it looks only for a cycle through that
// node's group, so an issue is not failed for a cycle it is not part of.
func JointDeadlock(edges []WaitEdge, only string) [][]string {
	parent := map[string]string{}
	var find func(string) string
	find = func(n string) string {
		p, ok := parent[n]
		if !ok || p == n {
			parent[n] = n
			return n
		}
		root := find(p)
		parent[n] = root
		return root
	}
	for _, e := range edges {
		find(e.Waiter)
		find(e.Blocker)
		if e.Mode == DependencyTogether {
			parent[find(e.Waiter)] = find(e.Blocker)
		}
	}
	members := map[string][]string{}
	var reps []string
	for n := range parent {
		r := find(n)
		if members[r] == nil {
			reps = append(reps, r)
		}
		members[r] = append(members[r], n)
	}
	for _, m := range members {
		slices.Sort(m)
	}
	slices.Sort(reps)
	waits := map[string][]string{}
	for _, e := range edges {
		if e.Mode != DependencyTogether {
			waits[find(e.Waiter)] = append(waits[find(e.Waiter)], find(e.Blocker))
		}
	}
	for _, g := range waits {
		slices.Sort(g)
	}
	if only != "" {
		reps = []string{find(only)}
	}
	for _, start := range reps {
		seen := map[string]bool{}
		var walk func(at string, path []string) []string
		walk = func(at string, path []string) []string {
			path = append(path, at)
			for _, next := range waits[at] {
				if next == start {
					return path
				}
				if !seen[next] {
					seen[next] = true
					if c := walk(next, path); c != nil {
						return c
					}
				}
			}
			return nil
		}
		if cycle := walk(start, nil); cycle != nil {
			out := make([][]string, len(cycle))
			for i, r := range cycle {
				out[i] = members[r]
			}
			return out
		}
	}
	return nil
}

// DeadlockError words the groups JointDeadlock found: the cycle of change sets
// that each wait for the next, a group's members joined by "+".
func DeadlockError(cycle [][]string) error {
	names := make([]string, 0, len(cycle)+1)
	for _, g := range cycle {
		names = append(names, strings.Join(g, "+"))
	}
	names = append(names, names[0])
	return fmt.Errorf("deadlock: the sub-issues that merge together (%s) wait for each other's merge or release in a cycle", strings.Join(names, " -> "))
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
