package domain

import (
	"fmt"
	"strings"
	"testing"
)

// D178: the planner's result is parsed strictly against the issue-breakdown contract.
func TestParseIssueBreakdown(t *testing.T) {
	good := `{"summary":"two stories","items":[
	  {"id":"s1","type":"story","title":"Search","body":"A search box."},
	  {"id":"t1","type":"task","title":"Index titles","body":"x","parent":"s1","flag":"search"},
	  {"id":"t2","type":"task","title":"Search box","body":"y","parent":"s1","blocked_by":["t1"]},
	  {"id":"b1","type":"bug","title":"Fix paging","body":"z"}]}`
	b, err := ParseIssueBreakdown([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Items) != 4 || b.Summary == "" || b.Items[2].BlockedBy[0] != "t1" || b.Items[1].Flag != "search" {
		t.Errorf("parsed = %+v", b)
	}

	// D214: a breakdown nests issues at any depth, and `issue` is a type.
	deep := `{"items":[
	  {"id":"a","type":"issue","title":"A","body":""},
	  {"id":"b","type":"task","title":"B","body":"","parent":"a"},
	  {"id":"c","type":"task","title":"C","body":"","parent":"b","flag":"deep"},
	  {"id":"d","type":"story","title":"D","body":"","parent":"c"}]}`
	if _, err := ParseIssueBreakdown([]byte(deep)); err != nil {
		t.Errorf("a nested breakdown of generic issues was refused: %v", err)
	}

	item := func(id, typ, extra string) string {
		return fmt.Sprintf(`{"id":%q,"type":%q,"title":"T","body":""%s}`, id, typ, extra)
	}
	wrap := func(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }
	bad := map[string]string{
		"not json":             `items: x`,
		"unknown field":        `{"items":[],"priority":1}`,
		"trailing data":        wrap(item("a", "task", "")) + ` {}`,
		"no items":             `{"items":[]}`,
		"too many items":       `{"items":[` + strings.TrimSuffix(strings.Repeat(item("a", "task", "")+",", MaxPlanItems+1), ",") + `]}`,
		"bad id":               wrap(item("A b", "task", "")),
		"duplicate id":         wrap(item("a", "task", ""), item("a", "task", "")),
		"epic item":            wrap(item("a", "epic", "")),
		"unknown type":         wrap(item("a", "chore", "")),
		"empty title":          wrap(`{"id":"a","type":"task","title":"  ","body":""}`),
		"title too long":       wrap(`{"id":"a","type":"task","title":"` + strings.Repeat("x", MaxPlanItemTitle+1) + `","body":""}`),
		"body too long":        wrap(`{"id":"a","type":"task","title":"T","body":"` + strings.Repeat("x", MaxPlanItemBody+1) + `"}`),
		"unknown parent":       wrap(item("a", "task", `,"parent":"zz"`)),
		"own parent":           wrap(item("a", "task", `,"parent":"a"`)),
		"unknown blocker":      wrap(item("a", "task", `,"blocked_by":["zz"]`)),
		"self blocker":         wrap(item("a", "task", `,"blocked_by":["a"]`)),
		"repeated blocker":     wrap(item("a", "task", ""), item("b", "task", `,"blocked_by":["a","a"]`)),
		"blocker cycle":        wrap(item("a", "task", `,"blocked_by":["b"]`), item("b", "task", `,"blocked_by":["a"]`)),
		"child blocks parent":  wrap(item("s", "story", `,"blocked_by":["a"]`), item("a", "task", `,"parent":"s"`)),
		"flag not a key":       wrap(item("a", "task", `,"flag":"New UI"`)),
		"flag on a bug":        wrap(item("a", "bug", `,"flag":"x"`)),
		"summary too long":     `{"summary":"` + strings.Repeat("x", MaxPlanSummary+1) + `","items":[` + item("a", "task", "") + `]}`,
		"blocker of ancestor":  wrap(item("s", "story", `,"blocked_by":["t"]`), item("t", "task", `,"parent":"s"`)),
		"blockers out of list": wrap(item("a", "task", `,"blocked_by":["b"]`)),
	}
	for name, raw := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseIssueBreakdown([]byte(raw)); err == nil {
				t.Errorf("accepted %s", raw)
			}
		})
	}
}

// D178: items are written parents first and blockers first, otherwise as listed.
func TestOrderPlanItems(t *testing.T) {
	items := []PlanItem{
		{ID: "t3", Type: IssueTask, Title: "c", Parent: "s1", BlockedBy: []string{"t2"}},
		{ID: "t2", Type: IssueTask, Title: "b", Parent: "s1", BlockedBy: []string{"x1"}},
		{ID: "t1", Type: IssueTask, Title: "a", Parent: "s1"},
		{ID: "s1", Type: IssueStory, Title: "story"},
		{ID: "x1", Type: IssueTask, Title: "loose"},
	}
	got, err := OrderPlanItems(items)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range got {
		ids = append(ids, it.ID)
	}
	// s1 comes before its children, x1 before t2, t2 before t3.
	if want := "s1 t1 x1 t2 t3"; strings.Join(ids, " ") != want {
		t.Errorf("order = %v, want %s", ids, want)
	}
	if items[0].ID != "t3" {
		t.Error("OrderPlanItems changed its input")
	}
}

func TestPlanProposalWrittenKey(t *testing.T) {
	p := PlanProposal{Written: []PlanWritten{{ID: "t1", Key: "gc-5"}}}
	if w, ok := p.WrittenKey("t1"); !ok || w.Key != "gc-5" {
		t.Errorf("WrittenKey(t1) = %+v, %v", w, ok)
	}
	if _, ok := p.WrittenKey("t2"); ok {
		t.Error("t2 was not written")
	}
}
