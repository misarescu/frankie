package domain

import (
	"strings"
	"testing"
)

var splitLinked = []string{"acme/api", "acme/proto", "acme/gateway-config", "acme/golib"}

func splitItem(id, repo string) PlanItem {
	return PlanItem{ID: id, Type: IssueTask, Title: "Part " + id, Body: "Do " + id, Repository: repo, Contract: "the contract of " + id}
}

// D198: a split is sub-issues in linked repositories, one each, with ordered edges.
func TestValidateSplit(t *testing.T) {
	two := func() []PlanItem { return []PlanItem{splitItem("p", "acme/proto"), splitItem("a", "acme/api")} }
	three := func() []PlanItem {
		return []PlanItem{splitItem("a", "acme/api"), splitItem("b", "acme/proto"), splitItem("c", "acme/golib")}
	}
	together := []PlanEdge{{From: "p", To: "a", Mode: DependencyTogether}}
	tests := []struct {
		name    string
		items   func() []PlanItem
		edges   []PlanEdge
		wantErr string
	}{
		{"two parts together", two, together, ""},
		{"released edge", two, []PlanEdge{{From: "p", To: "a", Mode: DependencyReleased}}, ""},
		{"no edges at all", two, nil, ""},
		{"repository without regard to case", func() []PlanItem { return []PlanItem{splitItem("p", "ACME/Proto"), splitItem("a", "acme/api")} }, nil, ""},
		{"one sub-issue", func() []PlanItem { return two()[:1] }, nil, "at least two"},
		{"not linked", func() []PlanItem { return []PlanItem{splitItem("p", "acme/proto"), splitItem("a", "acme/web")} }, nil, "not linked"},
		{"no repository", func() []PlanItem { it := two(); it[1].Repository = ""; return it }, nil, "repository is required"},
		{"a repository twice", func() []PlanItem { return []PlanItem{splitItem("p", "acme/api"), splitItem("a", "ACME/API")} }, nil, "one sub-issue per repository"},
		{"generic sub-issues (D214)", func() []PlanItem { it := two(); it[0].Type = IssueGeneric; it[1].Type = IssueGeneric; return it }, together, ""},
		{"a story is no sub-issue", func() []PlanItem { it := two(); it[0].Type = IssueStory; return it }, nil, "a task or an issue, not a story"},
		{"a bug is no sub-issue", func() []PlanItem { it := two(); it[0].Type = IssueBug; return it }, nil, "a task or an issue, not a bug"},
		{"a parent", func() []PlanItem { it := two(); it[1].Parent = "p"; return it }, nil, "directly under"},
		{"blockers instead of edges", func() []PlanItem { it := two(); it[1].BlockedBy = []string{"p"}; return it }, nil, "through edges"},
		{"contract too long", func() []PlanItem { it := two(); it[0].Contract = strings.Repeat("x", MaxPlanItemBody+1); return it }, nil, "contract is longer"},
		{"edge from nothing", two, []PlanEdge{{From: "zz", To: "a", Mode: DependencyTogether}}, `"zz" is not a sub-issue`},
		{"edge to nothing", two, []PlanEdge{{From: "p", To: "zz", Mode: DependencyTogether}}, `"zz" is not a sub-issue`},
		{"edge to itself", two, []PlanEdge{{From: "p", To: "p", Mode: DependencyTogether}}, "wait for itself"},
		{"blocks is not a split mode", two, []PlanEdge{{From: "p", To: "a", Mode: DependencyBlocks}}, "together or released"},
		{"no mode", two, []PlanEdge{{From: "p", To: "a"}}, "together or released"},
		{"an edge twice", two, []PlanEdge{{From: "p", To: "a", Mode: DependencyTogether}, {From: "p", To: "a", Mode: DependencyReleased}}, "listed twice"},
		{"a cycle", two, []PlanEdge{{From: "p", To: "a", Mode: DependencyTogether}, {From: "a", To: "p", Mode: DependencyReleased}}, "cycle"},
		{"a deadlock through a together-group", three, []PlanEdge{
			{From: "a", To: "b", Mode: DependencyTogether},
			{From: "a", To: "c", Mode: DependencyReleased},
			{From: "c", To: "b", Mode: DependencyReleased},
		}, "deadlock"},
		{"released between two members of one group", three, []PlanEdge{
			{From: "a", To: "b", Mode: DependencyTogether},
			{From: "b", To: "c", Mode: DependencyTogether},
			{From: "a", To: "c", Mode: DependencyReleased},
		}, "deadlock"},
		{"a released edge out of a group is fine", three, []PlanEdge{
			{From: "a", To: "b", Mode: DependencyTogether},
			{From: "a", To: "c", Mode: DependencyReleased},
		}, ""},
		{"too many edges", two, func() []PlanEdge {
			var e []PlanEdge
			for range MaxSplitEdges + 1 {
				e = append(e, PlanEdge{From: "p", To: "a", Mode: DependencyTogether})
			}
			return e
		}(), "edges, at most"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSplit(tt.items(), tt.edges, splitLinked)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("ValidateSplit = %v, want ok", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("ValidateSplit = %v, want an error with %q", err, tt.wantErr)
			}
		})
	}
}

// D198: the planner's split is parsed against the same contract as a breakdown, plus the split's rules.
func TestParseIssueSplit(t *testing.T) {
	good := `{"summary":"proto first, then the API and the gateway","items":[
	  {"id":"p","type":"task","title":"Add the field","body":"x","repository":"acme/proto","contract":"message Foo gains bar"},
	  {"id":"a","type":"task","title":"Read it","body":"y","repository":"acme/api","contract":"reads bar"},
	  {"id":"g","type":"task","title":"Route it","body":"z","repository":"acme/gateway-config"}],
	 "edges":[{"from":"p","to":"a","mode":"released"},{"from":"a","to":"g","mode":"together"}]}`
	b, err := ParseIssueSplit([]byte(good), splitLinked)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Items) != 3 || len(b.Edges) != 2 || b.Edges[0].Mode != DependencyReleased || b.Items[1].Repository != "acme/api" {
		t.Errorf("parsed = %+v", b)
	}
	for name, raw := range map[string]string{
		"not json":      `x`,
		"unknown field": `{"items":[],"extra":1}`,
		"trailing data": good + ` {}`,
		"no items":      `{"items":[]}`,
		"unlinked":      strings.Replace(good, `"acme/api"`, `"acme/other"`, 1),
		"bad edge mode": strings.Replace(good, `"released"`, `"after"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseIssueSplit([]byte(raw), splitLinked); err == nil {
				t.Errorf("accepted %s", raw)
			}
		})
	}
	// A breakdown of an epic has no repositories, contracts or edges.
	for name, raw := range map[string]string{
		"a repository": `{"items":[{"id":"a","type":"task","title":"T","body":"","repository":"acme/api"}]}`,
		"a contract":   `{"items":[{"id":"a","type":"task","title":"T","body":"","contract":"c"}]}`,
		"edges":        `{"items":[{"id":"a","type":"task","title":"T","body":""},{"id":"b","type":"task","title":"T","body":""}],"edges":[{"from":"a","to":"b","mode":"together"}]}`,
	} {
		t.Run("a breakdown with "+name, func(t *testing.T) {
			if _, err := ParseIssueBreakdown([]byte(raw)); err == nil {
				t.Errorf("a breakdown accepted %s", raw)
			}
		})
	}
}

// D198: sub-issues are written after the ones they wait for.
func TestOrderSplit(t *testing.T) {
	items := []PlanItem{splitItem("g", "acme/gateway-config"), splitItem("a", "acme/api"), splitItem("p", "acme/proto")}
	edges := []PlanEdge{{From: "p", To: "a", Mode: DependencyReleased}, {From: "a", To: "g", Mode: DependencyTogether}}
	got, err := OrderSplit(items, edges)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range got {
		ids = append(ids, it.ID)
	}
	if strings.Join(ids, ",") != "p,a,g" {
		t.Errorf("order = %v, want p,a,g", ids)
	}
	if got[1].BlockedBy[0] != "p" || EdgeMode(edges, "p", "a") != DependencyReleased || EdgeMode(edges, "g", "p") != DependencyBlocks {
		t.Errorf("blockers %v, modes %s/%s", got[1].BlockedBy, EdgeMode(edges, "p", "a"), EdgeMode(edges, "g", "p"))
	}
}

func TestSplitBody(t *testing.T) {
	if got := SplitBody(PlanItem{Body: "Do it.\n"}); got != "Do it.\n" {
		t.Errorf("no contract = %q", got)
	}
	if got, want := SplitBody(PlanItem{Body: "Do it.\n", Contract: " bar is a string "}), "Do it.\n\n## Contract with the other parts\n\nbar is a string\n"; got != want {
		t.Errorf("with a contract = %q, want %q", got, want)
	}
	if got := SplitBody(PlanItem{Contract: "c"}); got != "## Contract with the other parts\n\nc\n" {
		t.Errorf("no text = %q", got)
	}
}

// D198: a story that names several linked repositories needs a split unless it chose one.
func TestNeedsSplit(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"two repositories", "Add a field in acme/proto and read it in acme/api.", true},
		{"without regard to case", "ACME/Proto then Acme/API", true},
		{"in backticks and a list", "- `acme/proto`\n- (acme/golib)", true},
		{"one repository", "Change acme/api only.", false},
		{"none", "Make it faster.", false},
		{"a longer name is another repository", "acme/api-gateway and acme/proto-extra", false},
		{"a path inside a repository", "see acme/api/internal and acme/proto", true},
		{"someone else's repository", "other-acme/api and other-acme/proto", false},
		{"a Repo line chose one", "Repo: acme/api\n\nuses acme/proto and acme/golib", false},
		{"a sentence end", "Touches acme/proto. And acme/golib.", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NeedsSplit(tt.text, splitLinked); got != tt.want {
				t.Errorf("NeedsSplit(%q) = %v, want %v (names %v)", tt.text, got, tt.want, NamedRepos(tt.text, splitLinked))
			}
		})
	}
}
