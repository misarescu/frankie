package domain

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestTogetherComponent(t *testing.T) {
	ids := map[string]uuid.UUID{}
	id := func(k string) uuid.UUID {
		if ids[k] == uuid.Nil {
			ids[k] = uuid.New()
		}
		return ids[k]
	}
	dep := func(from, to string, mode DependencyMode) Dependency {
		return Dependency{IssueID: id(from), DependsOnID: id(to), Mode: mode}
	}
	sorted := func(keys ...string) []uuid.UUID {
		out := make([]uuid.UUID, len(keys))
		for i, k := range keys {
			out[i] = id(k)
		}
		slices.SortFunc(out, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
		return out
	}
	deps := []Dependency{
		dep("api", "proto", DependencyReleased),
		dep("gateway", "api", DependencyTogether),
		dep("api", "lib", DependencyTogether),
		dep("other", "gateway", DependencyBlocks),
		dep("plain", "proto", ""),
	}
	for _, c := range []struct {
		name string
		from string
		want []uuid.UUID
	}{
		{"an issue with no partner is alone", "proto", sorted("proto")},
		{"the edge counts in both directions", "api", sorted("api", "gateway", "lib")},
		{"and transitively", "lib", sorted("api", "gateway", "lib")},
		{"released and blocks edges join nothing", "other", sorted("other")},
		{"an edge with no mode is blocks", "plain", sorted("plain")},
	} {
		if got := TogetherComponent(id(c.from), deps); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// D199: the members of a together-group merge as one, so an edge that makes
// the group wait for a release that needs the group is a deadlock the
// uncontracted graph does not show.
func TestJointDeadlock(t *testing.T) {
	e := func(waiter, blocker string, mode DependencyMode) WaitEdge {
		return WaitEdge{Waiter: waiter, Blocker: blocker, Mode: mode}
	}
	through := []WaitEdge{e("b", "a", DependencyTogether), e("c", "a", DependencyReleased), e("b", "c", DependencyReleased)}
	tests := []struct {
		name  string
		edges []WaitEdge
		only  string
		want  bool
	}{
		{"together alone", []WaitEdge{e("b", "a", DependencyTogether)}, "", false},
		{"released chain", []WaitEdge{e("b", "a", DependencyReleased), e("c", "b", DependencyReleased)}, "", false},
		{"the mixed case of the spec", []WaitEdge{e("api", "proto", DependencyReleased), e("gateway", "api", DependencyTogether)}, "", false},
		{"through a group", through, "", true},
		{"the same, seen from a member", through, "a", true},
		{"the same, seen from a bystander", append(slices.Clone(through), e("z", "a", DependencyReleased)), "z", false},
		{"released inside a group", []WaitEdge{e("b", "a", DependencyTogether), e("c", "b", DependencyTogether), e("c", "a", DependencyReleased)}, "", true},
		{"blocks through a group", []WaitEdge{e("b", "a", DependencyTogether), e("c", "a", DependencyBlocks), e("b", "c", DependencyBlocks)}, "", true},
		{"a plain cycle", []WaitEdge{e("b", "a", DependencyReleased), e("a", "b", DependencyBlocks)}, "", true},
		{"a diamond of groups", []WaitEdge{e("b", "a", DependencyReleased), e("c", "a", DependencyReleased), e("d", "b", DependencyReleased), e("d", "c", DependencyTogether), e("c", "e", DependencyTogether)}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := JointDeadlock(tt.edges, tt.only); (got != nil) != tt.want {
				t.Fatalf("JointDeadlock = %v, want deadlock %v", got, tt.want)
			}
		})
	}
}

func TestDependencyWaitMode(t *testing.T) {
	if got := (Dependency{}).WaitMode(); got != DependencyBlocks {
		t.Errorf("no mode = %q, want blocks", got)
	}
	if got := (Dependency{Mode: DependencyTogether}).WaitMode(); got != DependencyTogether {
		t.Errorf("together = %q", got)
	}
}
