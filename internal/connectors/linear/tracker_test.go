package linear

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

func issueData(id, ident string, number int, stateType string) map[string]any {
	return map[string]any{
		"id": id, "identifier": ident, "number": number, "title": "title " + ident,
		"description": "body " + ident, "url": "https://linear.app/x/issue/" + ident,
		"updatedAt": "2026-12-04T10:00:00.000Z",
		"creator":   map[string]any{"name": "Ada"}, "team": map[string]any{"key": "FL"},
		"labels":           map[string]any{"nodes": []any{map[string]any{"name": "factory"}}},
		"state":            map[string]any{"type": stateType},
		"children":         map[string]any{"nodes": []any{}},
		"inverseRelations": map[string]any{"nodes": []any{}},
	}
}

var teamReply = map[string]any{"teams": map[string]any{"nodes": []any{map[string]any{
	"id": "team-1", "key": "FL",
	"states": map[string]any{"nodes": []any{
		map[string]any{"id": "s-todo", "name": "Todo", "type": "unstarted", "position": 1},
		map[string]any{"id": "s-review", "name": "In Review", "type": "started", "position": 3},
		map[string]any{"id": "s-prog", "name": "In Progress", "type": "started", "position": 2},
		map[string]any{"id": "s-done", "name": "Done", "type": "completed", "position": 4},
		map[string]any{"id": "s-ship", "name": "Shipped", "type": "completed", "position": 5},
		map[string]any{"id": "s-cancel", "name": "Canceled", "type": "canceled", "position": 6},
		map[string]any{"id": "s-dup", "name": "Duplicate", "type": "canceled", "position": 7},
	}},
}}}}

func newTracker(t *testing.T, h func(c gqlCall) gqlReply, opts ...Option) (*Tracker, *[]gqlCall) {
	t.Helper()
	srv, calls := fakeLinear(t, h)
	tr, err := testConnector(srv).NewTracker(tokenConn(), "FL", opts...)
	if err != nil {
		t.Fatal(err)
	}
	return tr, calls
}

func TestTrackerKindAndScope(t *testing.T) {
	tr, err := Connector{}.NewTracker(tokenConn(), "FL")
	if err != nil || tr.Kind() != tracker.KindLinear || tr.Scope() != "FL" {
		t.Fatalf("Tracker = %v, %v", tr, err)
	}
}

func TestTrackerCapabilities(t *testing.T) {
	want := tracker.Capabilities{SubIssues: true, Blockers: true, BodyUpdate: true, OwnKeys: true, Filter: true}
	if got := (&Tracker{}).Capabilities(); got != want {
		t.Errorf("Capabilities = %+v", got)
	}
}

// filterOf returns the "and" clauses of a List request, as JSON.
func filterOf(t *testing.T, c gqlCall) []string {
	t.Helper()
	f, _ := c.Vars["filter"].(map[string]any)
	and, _ := f["and"].([]any)
	var out []string
	for _, a := range and {
		b, _ := json.Marshal(a)
		out = append(out, string(b))
	}
	return out
}

func TestTrackerListByLabelPaginates(t *testing.T) {
	tr, calls := newTracker(t, func(c gqlCall) gqlReply {
		if c.Vars["after"] == nil {
			return gqlReply{Data: map[string]any{"issues": map[string]any{
				"nodes":    []any{issueData("u1", "FL-1", 1, "started")},
				"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "cur"},
			}}}
		}
		return gqlReply{Data: map[string]any{"issues": map[string]any{
			"nodes":    []any{issueData("u2", "FL-2", 2, "unstarted")},
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": "cur2"},
		}}}
	})
	got, err := tr.List(t.Context(), tracker.Query{Label: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Ref != "linear:u1" || got[1].Key != "FL-2" {
		t.Fatalf("List = %+v", got)
	}
	if len(*calls) != 2 || (*calls)[1].Vars["after"] != "cur" || (*calls)[0].Vars["first"] != float64(pageSize) {
		t.Errorf("calls = %+v", *calls)
	}
	want := []string{
		`{"team":{"key":{"eq":"FL"}}}`,
		`{"state":{"type":{"nin":["completed","canceled"]}}}`,
		`{"labels":{"name":{"eqIgnoreCase":"factory"}}}`,
	}
	if gotF := filterOf(t, (*calls)[0]); !slices.Equal(gotF, want) {
		t.Errorf("filter = %v, want %v", gotF, want)
	}
}

func TestTrackerListFilterReplacesLabel(t *testing.T) {
	tr, calls := newTracker(t, func(gqlCall) gqlReply {
		return gqlReply{Data: map[string]any{"issues": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{}}}}
	})
	if _, err := tr.List(t.Context(), tracker.Query{Label: "ignored", Filter: `{"assignee":{"isMe":{"eq":true}}}`}); err != nil {
		t.Fatal(err)
	}
	got := filterOf(t, (*calls)[0])
	if len(got) != 3 || got[2] != `{"assignee":{"isMe":{"eq":true}}}` || strings.Contains(strings.Join(got, ""), "ignored") {
		t.Errorf("filter = %v", got)
	}
	for _, bad := range []string{`not json`, `[1]`, `null`} {
		if _, err := tr.List(t.Context(), tracker.Query{Filter: bad}); err == nil {
			t.Errorf("filter %q accepted", bad)
		}
	}
}

func TestTrackerChildrenAndBlockedBy(t *testing.T) {
	tr, calls := newTracker(t, func(c gqlCall) gqlReply {
		switch {
		case strings.Contains(c.Query, "children(first: $first"):
			return gqlReply{Data: map[string]any{"issue": map[string]any{"children": map[string]any{
				"nodes":    []any{issueData("c1", "FL-5", 5, "completed"), issueData("c2", "FL-6", 6, "started")},
				"pageInfo": map[string]any{"hasNextPage": false},
			}}}}
		default:
			return gqlReply{Data: map[string]any{"issue": map[string]any{"inverseRelations": map[string]any{"nodes": []any{
				map[string]any{"type": "blocks", "issue": issueData("b1", "FL-3", 3, "started")},
				map[string]any{"type": "related", "issue": issueData("r1", "FL-4", 4, "started")},
				map[string]any{"type": "blocks", "issue": issueData("b1", "FL-3", 3, "started")},
			}}}}}
		}
	})
	parent := domain.ExternalIssue{Ref: "linear:p1", SubIssues: 2}
	kids, err := tr.Children(t.Context(), parent)
	if err != nil || len(kids) != 2 || kids[0].Open || !kids[1].Open {
		t.Fatalf("Children = %+v, %v", kids, err)
	}
	if (*calls)[0].Vars["id"] != "p1" {
		t.Errorf("children of %v", (*calls)[0].Vars["id"])
	}
	blockers, err := tr.BlockedBy(t.Context(), domain.ExternalIssue{Ref: "linear:p1", OpenBlockers: 1})
	if err != nil || len(blockers) != 1 || blockers[0].Key != "FL-3" {
		t.Fatalf("BlockedBy = %+v, %v", blockers, err)
	}
}

func TestTrackerGet(t *testing.T) {
	tests := []struct {
		name  string
		reply gqlReply
		gone  bool
	}{
		{"found", gqlReply{Data: map[string]any{"issue": issueData("u1", "FL-1", 1, "started")}}, false},
		{"entity not found", gqlReply{Errors: []map[string]any{{"message": "Entity not found: Issue"}}}, true},
		{"null issue", gqlReply{Data: map[string]any{"issue": nil}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr, calls := newTracker(t, func(gqlCall) gqlReply { return tc.reply })
			got, err := tr.Get(t.Context(), "linear:u1")
			if (*calls)[0].Vars["id"] != "u1" {
				t.Errorf("id = %v", (*calls)[0].Vars["id"])
			}
			if tc.gone {
				if !errors.Is(err, domain.ErrExternalIssueGone) {
					t.Fatalf("err = %v, want gone", err)
				}
				return
			}
			if err != nil || got.Key != "FL-1" || got.Ref != "linear:u1" {
				t.Fatalf("Get = %+v, %v", got, err)
			}
		})
	}
	tr, _ := newTracker(t, func(gqlCall) gqlReply { return gqlReply{Errors: []map[string]any{{"message": "boom"}}} })
	if _, err := tr.Get(t.Context(), "linear:u1"); err == nil || errors.Is(err, domain.ErrExternalIssueGone) {
		t.Errorf("other error = %v", err)
	}
	if _, err := tr.Get(t.Context(), "https://github.com/o/r/issues/1"); err == nil {
		t.Error("a foreign ref was accepted")
	}
}

func TestTrackerUpdateStatus(t *testing.T) {
	tests := []struct {
		name   string
		status domain.IssueStatus
		names  map[domain.IssueStatus]string
		state  string // the stateId written; "" writes nothing
	}{
		{"running starts at the lowest started position", domain.IssueRunning, nil, "s-prog"},
		{"merged completes", domain.IssueMerged, nil, "s-done"},
		{"released completes", domain.IssueReleased, nil, "s-done"},
		{"canceled cancels", domain.IssueCanceled, nil, "s-cancel"},
		{"ready is no write", domain.IssueReady, nil, ""},
		{"failed is no write", domain.IssueFailed, nil, ""},
		{"override by name, any case", domain.IssueMerged, map[domain.IssueStatus]string{domain.IssueMerged: "shipped"}, "s-ship"},
		{"override of an otherwise silent status", domain.IssueQueued, map[domain.IssueStatus]string{domain.IssueQueued: "In Review"}, "s-review"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr, calls := newTracker(t, func(c gqlCall) gqlReply {
				if strings.Contains(c.Query, "teams(") {
					return gqlReply{Data: teamReply}
				}
				return gqlReply{Data: map[string]any{"issueUpdate": map[string]any{"success": true, "issue": issueData("u1", "FL-1", 1, "started")}}}
			}, WithStatusNames(tc.names))
			if err := tr.UpdateStatus(t.Context(), "linear:u1", tc.status); err != nil {
				t.Fatal(err)
			}
			var writes []gqlCall
			for _, c := range *calls {
				if strings.HasPrefix(c.Query, "mutation") {
					writes = append(writes, c)
				}
			}
			if tc.state == "" {
				if len(*calls) != 0 {
					t.Errorf("calls = %v, want none", *calls)
				}
				return
			}
			if len(writes) != 1 || writes[0].Vars["id"] != "u1" {
				t.Fatalf("writes = %+v", writes)
			}
			if in, _ := writes[0].Vars["input"].(map[string]any); in["stateId"] != tc.state {
				t.Errorf("input = %v, want stateId %s", in, tc.state)
			}
		})
	}
}

func TestTrackerUpdateStatusReadsTeamStatesOnce(t *testing.T) {
	tr, calls := newTracker(t, func(c gqlCall) gqlReply {
		if strings.Contains(c.Query, "teams(") {
			return gqlReply{Data: teamReply}
		}
		return gqlReply{Data: map[string]any{"issueUpdate": map[string]any{"success": true, "issue": issueData("u1", "FL-1", 1, "started")}}}
	})
	for range 3 {
		if err := tr.UpdateStatus(t.Context(), "linear:u1", domain.IssueRunning); err != nil {
			t.Fatal(err)
		}
	}
	teams := 0
	for _, c := range *calls {
		if strings.Contains(c.Query, "teams(") {
			teams++
		}
	}
	if teams != 1 {
		t.Errorf("read the team %d times, want 1", teams)
	}
}

func TestTrackerUpdateStatusErrors(t *testing.T) {
	reply := func(teamData any) func(gqlCall) gqlReply {
		return func(c gqlCall) gqlReply { return gqlReply{Data: teamData} }
	}
	t.Run("unknown override name", func(t *testing.T) {
		tr, _ := newTracker(t, reply(teamReply), WithStatusNames(map[domain.IssueStatus]string{domain.IssueMerged: "Nope"}))
		if err := tr.UpdateStatus(t.Context(), "linear:u1", domain.IssueMerged); err == nil || !strings.Contains(err.Error(), "Nope") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("no state of the type", func(t *testing.T) {
		empty := map[string]any{"teams": map[string]any{"nodes": []any{map[string]any{"id": "t", "key": "FL", "states": map[string]any{"nodes": []any{}}}}}}
		tr, _ := newTracker(t, reply(empty))
		if err := tr.UpdateStatus(t.Context(), "linear:u1", domain.IssueRunning); err == nil {
			t.Error("no error")
		}
	})
	t.Run("unknown team", func(t *testing.T) {
		tr, _ := newTracker(t, reply(map[string]any{"teams": map[string]any{"nodes": []any{}}}))
		if err := tr.UpdateStatus(t.Context(), "linear:u1", domain.IssueRunning); err == nil || !strings.Contains(err.Error(), "no team") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestTrackerComment(t *testing.T) {
	tr, calls := newTracker(t, func(gqlCall) gqlReply {
		return gqlReply{Data: map[string]any{"commentCreate": map[string]any{"success": true}}}
	})
	if err := tr.Comment(t.Context(), "linear:u1", "Frankie started"); err != nil {
		t.Fatal(err)
	}
	in, _ := (*calls)[0].Vars["input"].(map[string]any)
	if in["issueId"] != "u1" || in["body"] != "Frankie started" {
		t.Errorf("input = %v", in)
	}
}

// createHandler fakes the team, its labels and the creations of CreateIssue.
func createHandler(failRelationFor string) func(gqlCall) gqlReply {
	return func(c gqlCall) gqlReply {
		switch {
		case strings.Contains(c.Query, "teams("):
			return gqlReply{Data: teamReply}
		case strings.Contains(c.Query, "issueLabels("):
			return gqlReply{Data: map[string]any{"issueLabels": map[string]any{"nodes": []any{
				map[string]any{"id": "l-ws", "name": "Bug", "team": nil},
				map[string]any{"id": "l-team", "name": "factory", "team": map[string]any{"id": "team-1"}},
				map[string]any{"id": "l-ws2", "name": "factory", "team": nil},
			}}}}
		case strings.Contains(c.Query, "issueLabelCreate"):
			return gqlReply{Data: map[string]any{"issueLabelCreate": map[string]any{"success": true, "issueLabel": map[string]any{"id": "l-new"}}}}
		case strings.Contains(c.Query, "issueRelationCreate"):
			in, _ := c.Vars["input"].(map[string]any)
			if in["issueId"] == failRelationFor {
				return gqlReply{Errors: []map[string]any{{"message": "relation refused"}}}
			}
			return gqlReply{Data: map[string]any{"issueRelationCreate": map[string]any{"success": true}}}
		default:
			return gqlReply{Data: map[string]any{"issueCreate": map[string]any{"success": true, "issue": issueData("new1", "FL-20", 20, "unstarted")}}}
		}
	}
}

func TestTrackerCreateIssue(t *testing.T) {
	tr, calls := newTracker(t, createHandler(""))
	got, err := tr.CreateIssue(t.Context(), domain.NewExternalIssue{
		Title: "Add search", Body: "details", Labels: []string{"factory", "frontend"}, Type: domain.IssueBug,
		ParentRef: "linear:parent", BlockedBy: []string{"linear:b1", "linear:b2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != "linear:new1" || got.Key != "FL-20" {
		t.Errorf("created = %+v", got)
	}
	var create map[string]any
	var relations []map[string]any
	var labelCreated []any
	for _, c := range *calls {
		in, _ := c.Vars["input"].(map[string]any)
		switch {
		case strings.Contains(c.Query, "issueCreate"):
			create = in
		case strings.Contains(c.Query, "issueRelationCreate"):
			relations = append(relations, in)
		case strings.Contains(c.Query, "issueLabelCreate"):
			labelCreated = append(labelCreated, in["name"], in["teamId"])
		}
	}
	if create["teamId"] != "team-1" || create["title"] != "Add search" || create["description"] != "details" || create["parentId"] != "parent" {
		t.Errorf("issueCreate input = %v", create)
	}
	// factory resolves to the team's label, bug (the type label) to the workspace's Bug, frontend is created.
	wantLabels := []any{"l-team", "l-new", "l-ws"}
	gotLabels, _ := create["labelIds"].([]any)
	if len(gotLabels) != 3 || !slices.Contains(gotLabels, wantLabels[0]) || !slices.Contains(gotLabels, wantLabels[1]) || !slices.Contains(gotLabels, wantLabels[2]) {
		t.Errorf("labelIds = %v, want %v", gotLabels, wantLabels)
	}
	if !slices.Equal(labelCreated, []any{"frontend", "team-1"}) {
		t.Errorf("labels created = %v", labelCreated)
	}
	if len(relations) != 2 || relations[0]["issueId"] != "b1" || relations[0]["relatedIssueId"] != "new1" || relations[0]["type"] != "blocks" || relations[1]["issueId"] != "b2" {
		t.Errorf("relations = %v", relations)
	}
}

func TestTrackerCreateIssuePartialOnRelationFailure(t *testing.T) {
	tr, _ := newTracker(t, createHandler("b2"))
	_, err := tr.CreateIssue(t.Context(), domain.NewExternalIssue{Title: "t", BlockedBy: []string{"linear:b1", "linear:b2"}})
	var partial *domain.PartialIssueError
	if !errors.As(err, &partial) || partial.Issue.Ref != "linear:new1" || !strings.Contains(partial.Err.Error(), "linear:b2") {
		t.Fatalf("err = %v, want a PartialIssueError for b2", err)
	}
}

func TestTrackerCreateIssueRejectsBadInput(t *testing.T) {
	tr, calls := newTracker(t, createHandler(""))
	for _, in := range []domain.NewExternalIssue{
		{Title: " "},
		{Title: "t", ParentRef: "https://github.com/o/r/issues/1"},
		{Title: "t", BlockedBy: []string{"jira:1"}},
	} {
		if _, err := tr.CreateIssue(t.Context(), in); err == nil {
			t.Errorf("%+v accepted", in)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("a bad issue reached Linear: %v", *calls)
	}
}

func TestTrackerUpdateIssueBody(t *testing.T) {
	read := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	newer := issueData("u1", "FL-1", 1, "started")
	newer["updatedAt"] = "2026-12-04T11:00:00.000Z"
	updated := issueData("u1", "FL-1", 1, "started")
	updated["description"] = "new body"
	handler := func(current map[string]any) func(gqlCall) gqlReply {
		return func(c gqlCall) gqlReply {
			if strings.HasPrefix(c.Query, "mutation") {
				return gqlReply{Data: map[string]any{"issueUpdate": map[string]any{"success": true, "issue": updated}}}
			}
			return gqlReply{Data: map[string]any{"issue": current}}
		}
	}
	t.Run("unchanged is written", func(t *testing.T) {
		tr, calls := newTracker(t, handler(issueData("u1", "FL-1", 1, "started")))
		got, err := tr.UpdateIssueBody(t.Context(), "linear:u1", "new body", read)
		if err != nil || got.Body != "new body" {
			t.Fatalf("got %+v, %v", got, err)
		}
		in, _ := (*calls)[1].Vars["input"].(map[string]any)
		if in["description"] != "new body" {
			t.Errorf("input = %v", in)
		}
	})
	t.Run("changed is refused with the newer issue", func(t *testing.T) {
		tr, calls := newTracker(t, handler(newer))
		_, err := tr.UpdateIssueBody(t.Context(), "linear:u1", "new body", read)
		var changed *domain.IssueChangedError
		if !errors.As(err, &changed) || !errors.Is(err, domain.ErrIssueChanged) || !changed.Newer.UpdatedAt.After(read) {
			t.Fatalf("err = %v", err)
		}
		if len(*calls) != 1 {
			t.Errorf("wrote after a mismatch: %d calls", len(*calls))
		}
	})
}

func TestTrackerWithStatusNames(t *testing.T) { // M19, D233 (3), D241
	base, calls := newTracker(t, func(c gqlCall) gqlReply {
		if strings.Contains(c.Query, "teams(") {
			return gqlReply{Data: teamReply}
		}
		return gqlReply{Data: map[string]any{"issueUpdate": map[string]any{"success": true, "issue": issueData("u1", "FL-1", 1, "started")}}}
	})
	var namer tracker.StatusNamer = base
	named := namer.WithStatusNames(map[domain.IssueStatus]string{
		domain.IssueRunning: "In Review", domain.IssueMerged: "shipped", domain.IssueCanceled: "Duplicate"})
	if named.Kind() != tracker.KindLinear || named.Scope() != "FL" {
		t.Errorf("named tracker = %s %s", named.Kind(), named.Scope())
	}
	want := map[domain.IssueStatus]string{
		domain.IssueRunning: "s-review", domain.IssueMerged: "s-ship", domain.IssueReleased: "s-ship", domain.IssueCanceled: "s-dup"}
	for status, state := range want {
		*calls = nil
		if err := named.UpdateStatus(t.Context(), "linear:u1", status); err != nil {
			t.Fatalf("%s: %v", status, err)
		}
		var got any
		for _, c := range *calls {
			if in, ok := c.Vars["input"].(map[string]any); ok {
				got = in["stateId"]
			}
		}
		if got != state {
			t.Errorf("%s wrote state %v, want %s", status, got, state)
		}
	}
	// The original keeps choosing by type: naming returns a new tracker.
	*calls = nil
	if err := base.UpdateStatus(t.Context(), "linear:u1", domain.IssueMerged); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if in, ok := c.Vars["input"].(map[string]any); ok && in["stateId"] != "s-done" {
			t.Errorf("the unnamed tracker wrote %v, want s-done", in["stateId"])
		}
	}
	// A status without a name keeps the type's first state.
	partial := namer.WithStatusNames(map[domain.IssueStatus]string{domain.IssueRunning: "In Review"})
	*calls = nil
	if err := partial.UpdateStatus(t.Context(), "linear:u1", domain.IssueCanceled); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if in, ok := c.Vars["input"].(map[string]any); ok && in["stateId"] != "s-cancel" {
			t.Errorf("an unnamed cancel wrote %v, want s-cancel", in["stateId"])
		}
	}
}
