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

func TestDependencyWaitMode(t *testing.T) {
	if got := (Dependency{}).WaitMode(); got != DependencyBlocks {
		t.Errorf("no mode = %q, want blocks", got)
	}
	if got := (Dependency{Mode: DependencyTogether}).WaitMode(); got != DependencyTogether {
		t.Errorf("together = %q", got)
	}
}
