package linear

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

func TestIssueNodeMapsToExternalIssue(t *testing.T) {
	const raw = `{
	  "id": "uuid-1", "identifier": "FL-12", "number": 12, "title": "Fix login",
	  "description": "## Steps", "url": "https://linear.app/acme/issue/FL-12/fix-login",
	  "updatedAt": "2026-12-04T10:00:00.000Z",
	  "creator": {"name": "Ada"}, "team": {"key": "FL"},
	  "labels": {"nodes": [{"name": "bug"}, {"name": "factory"}]},
	  "state": {"type": "started"},
	  "children": {"nodes": [{"id": "a"}, {"id": "b"}]},
	  "inverseRelations": {"nodes": [
	    {"type": "blocks", "issue": {"id": "x", "state": {"type": "started"}}},
	    {"type": "blocks", "issue": {"id": "y", "state": {"type": "completed"}}},
	    {"type": "related", "issue": {"id": "z", "state": {"type": "started"}}}
	  ]}
	}`
	var n issueNode
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		t.Fatal(err)
	}
	want := domain.ExternalIssue{
		Ref: "linear:uuid-1", Scope: "FL", Number: 12, Key: "FL-12",
		URL:   "https://linear.app/acme/issue/FL-12/fix-login",
		Title: "Fix login", Body: "## Steps", Author: "Ada", Labels: []string{"bug", "factory"},
		Open: true, UpdatedAt: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		SubIssues: 2, OpenBlockers: 1,
	}
	got := n.external("OTHER")
	if got.Ref != want.Ref || got.Scope != want.Scope || got.Number != want.Number || got.Key != want.Key ||
		got.URL != want.URL || got.Title != want.Title || got.Body != want.Body || got.Author != want.Author ||
		!slices.Equal(got.Labels, want.Labels) || got.SourceType != "" || got.Open != want.Open ||
		!got.UpdatedAt.Equal(want.UpdatedAt) || got.SubIssues != want.SubIssues || got.OpenBlockers != want.OpenBlockers {
		t.Errorf("external = %+v\nwant %+v", got, want)
	}
}

func TestIssueNodeOpenAndDefaults(t *testing.T) {
	tests := []struct {
		state string
		open  bool
	}{{"backlog", true}, {"unstarted", true}, {"started", true}, {"triage", true}, {"completed", false}, {"canceled", false}}
	for _, tc := range tests {
		n := issueNode{ID: "i"}
		n.State.Type = tc.state
		got := n.external("FL")
		if got.Open != tc.open {
			t.Errorf("state %s: Open = %v, want %v", tc.state, got.Open, tc.open)
		}
		if got.Scope != "FL" || got.Body != "" || got.Author != "" {
			t.Errorf("state %s: defaults = %+v", tc.state, got)
		}
	}
}

func TestIssueID(t *testing.T) {
	if id, err := issueID("linear:abc"); err != nil || id != "abc" {
		t.Errorf("issueID = %q, %v", id, err)
	}
	for _, bad := range []string{"", "linear:", "jira:1", "https://github.com/o/r/issues/1"} {
		if _, err := issueID(bad); err == nil {
			t.Errorf("issueID(%q) succeeded", bad)
		}
	}
}

func TestGoneMapsOnlyNotFound(t *testing.T) {
	notFound := &APIError{Errors: []GraphQLError{{Message: "Entity not found: Issue"}}}
	if err := gone("linear:x", notFound); !errors.Is(err, domain.ErrExternalIssueGone) {
		t.Errorf("not found: %v", err)
	}
	other := &APIError{Errors: []GraphQLError{{Message: "Forbidden"}}}
	if err := gone("linear:x", other); errors.Is(err, domain.ErrExternalIssueGone) {
		t.Errorf("forbidden mapped to gone: %v", err)
	}
	if err := gone("linear:x", nil); err != nil {
		t.Errorf("nil: %v", err)
	}
}
