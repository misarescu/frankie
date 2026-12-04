package jira

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

func tr(id, name, cat string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"to":{"name":%q,"statusCategory":{"key":%q}}}`, id, "go "+name, name, cat)
}

const (
	todoCat = "new"
	doingCt = "indeterminate"
	doneCat = "done"
)

// statusServer serves an issue in category cur with transitions ts and records
// the transition posted and the comments written.
type statusServer struct {
	t           *testing.T
	cur         string
	ts          []string
	moved       string
	comments    int
	transitions int
}

func (s *statusServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/10042":
		_, _ = fmt.Fprintf(w, `{"fields":{"status":{"statusCategory":{"key":%q}}}}`, s.cur)
	case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/10042/transitions":
		s.transitions++
		_, _ = fmt.Fprintf(w, `{"transitions":[%s]}`, strings.Join(s.ts, ","))
	case r.Method == "POST" && r.URL.Path == "/rest/api/3/issue/10042/transitions":
		var b struct{ Transition struct{ ID string } }
		_ = json.NewDecoder(r.Body).Decode(&b)
		s.moved = b.Transition.ID
		w.WriteHeader(204)
	case r.Method == "POST" && r.URL.Path == "/rest/api/3/issue/10042/comment":
		s.comments++
		w.WriteHeader(201)
	default:
		s.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}
}

func TestUpdateStatus(t *testing.T) {
	workflow := []string{tr("11", "In Progress", doingCt), tr("12", "In Review", doingCt), tr("21", "Won't do", doneCat), tr("31", "Done", doneCat)}
	tests := []struct {
		name         string
		cur          string
		ts           []string
		status       domain.IssueStatus
		wantMoved    string
		wantComments int
	}{
		{"running takes the first in-progress status", todoCat, workflow, domain.IssueRunning, "11", 0},
		{"running when already in progress", doingCt, workflow, domain.IssueRunning, "", 0},
		{"running when already done", doneCat, workflow, domain.IssueRunning, "", 0},
		{"merged skips the cancel-like done status", doingCt, workflow, domain.IssueMerged, "31", 0},
		{"released completes too", doingCt, workflow, domain.IssueReleased, "31", 0},
		{"merged when already done", doneCat, workflow, domain.IssueMerged, "", 0},
		{"canceled takes Won't do", doingCt, workflow, domain.IssueCanceled, "21", 0},
		{"canceled takes Cancelled", todoCat, []string{tr("5", "Done", doneCat), tr("6", "Cancelled", doneCat)}, domain.IssueCanceled, "6", 0},
		{"canceled with only Done completes and comments", todoCat, []string{tr("5", "Done", doneCat)}, domain.IssueCanceled, "5", 1},
		{"canceled when already done", doneCat, workflow, domain.IssueCanceled, "", 0},
		{"other statuses change nothing", todoCat, workflow, domain.IssueFailed, "", 0},
		{"awaiting human changes nothing", todoCat, workflow, domain.IssueAwaitingHuman, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &statusServer{t: t, cur: tt.cur, ts: tt.ts}
			if err := testTracker(t, s).UpdateStatus(t.Context(), "jira:10042", tt.status); err != nil {
				t.Fatal(err)
			}
			if s.moved != tt.wantMoved || s.comments != tt.wantComments {
				t.Errorf("moved %q comments %d, want %q %d", s.moved, s.comments, tt.wantMoved, tt.wantComments)
			}
		})
	}
}

func TestUpdateStatusNoTransition(t *testing.T) {
	s := &statusServer{t: t, cur: todoCat, ts: []string{tr("21", "Won't do", doneCat)}}
	for _, st := range []domain.IssueStatus{domain.IssueRunning, domain.IssueMerged} {
		if err := testTracker(t, s).UpdateStatus(t.Context(), "jira:10042", st); err == nil {
			t.Errorf("%s: want an error when the workflow has no such transition", st)
		}
	}
	if s.moved != "" {
		t.Errorf("moved to %q", s.moved)
	}
}

func TestUpdateStatusOverrides(t *testing.T) {
	ts := []string{tr("11", "In Progress", doingCt), tr("12", "Building", doingCt), tr("31", "Done", doneCat), tr("32", "Shipped", doneCat)}
	opts := Options{Retry: fastRetry, Statuses: map[string]string{"running": "building", "merged": "Shipped", "canceled": "Nowhere"}}
	for _, tt := range []struct {
		status    domain.IssueStatus
		wantMoved string
		wantErr   bool
	}{
		{domain.IssueRunning, "12", false},
		{domain.IssueMerged, "32", false},
		{domain.IssueReleased, "31", false}, // no override: the default rule
		{domain.IssueCanceled, "", true},    // an override with no such transition is an error
	} {
		s := &statusServer{t: t, cur: todoCat, ts: ts}
		got, err := New(opts).Tracker(testConn(t, s), "FS")
		if err != nil {
			t.Fatal(err)
		}
		err = got.UpdateStatus(t.Context(), "jira:10042", tt.status)
		if (err != nil) != tt.wantErr || s.moved != tt.wantMoved {
			t.Errorf("%s: moved %q err %v, want %q error %v", tt.status, s.moved, err, tt.wantMoved, tt.wantErr)
		}
	}
}

func TestUpdateStatusGone(t *testing.T) {
	err := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })).
		UpdateStatus(t.Context(), "jira:10042", domain.IssueMerged)
	if err == nil || !strings.Contains(err.Error(), domain.ErrExternalIssueGone.Error()) {
		t.Errorf("err = %v", err)
	}
}

func TestCancelNames(t *testing.T) {
	for name, want := range map[string]bool{"Canceled": true, "cancelled": true, "Won't do": true, "WON'T FIX": true, "Won’t do": true, "Done": false, "Closed": false} {
		if cancelName(name) != want {
			t.Errorf("cancelName(%q) = %v", name, !want)
		}
	}
	for name, want := range map[string]bool{"Canceled": true, "Rejected": true, "Duplicate": true, "Done": false, "Released": false} {
		if cancelLike(name) != want {
			t.Errorf("cancelLike(%q) = %v", name, !want)
		}
	}
}

func TestWithStatusNames(t *testing.T) { // M19, D233 (3), D241
	ts := []string{tr("11", "In Progress", doingCt), tr("12", "Building", doingCt), tr("31", "Done", doneCat), tr("32", "Shipped", doneCat), tr("33", "Duplicate", doneCat)}
	opts := Options{Retry: fastRetry, Statuses: map[string]string{"running": "building"}}
	for _, tt := range []struct {
		status    domain.IssueStatus
		wantMoved string
	}{
		{domain.IssueRunning, "12"},  // the connector's name stays when the project names none
		{domain.IssueMerged, "32"},   // the project's name
		{domain.IssueReleased, "32"}, // completion is written for released too
		{domain.IssueCanceled, "33"}, // the project's name
	} {
		s := &statusServer{t: t, cur: todoCat, ts: ts}
		base, err := New(opts).Tracker(testConn(t, s), "FS")
		if err != nil {
			t.Fatal(err)
		}
		var namer tracker.StatusNamer = base.(*Tracker)
		named := namer.WithStatusNames(map[domain.IssueStatus]string{domain.IssueMerged: "shipped", domain.IssueCanceled: "Duplicate"})
		if named.Kind() != tracker.KindJira || named.Scope() != "FS" {
			t.Fatalf("named tracker = %s %s", named.Kind(), named.Scope())
		}
		if err := named.UpdateStatus(t.Context(), "jira:10042", tt.status); err != nil || s.moved != tt.wantMoved {
			t.Errorf("%s: moved %q err %v, want %q", tt.status, s.moved, err, tt.wantMoved)
		}
	}
	// The tracker it came from is unchanged.
	s := &statusServer{t: t, cur: todoCat, ts: ts}
	base, err := New(opts).Tracker(testConn(t, s), "FS")
	if err != nil {
		t.Fatal(err)
	}
	base.(*Tracker).WithStatusNames(map[domain.IssueStatus]string{domain.IssueMerged: "Shipped"})
	if err := base.UpdateStatus(t.Context(), "jira:10042", domain.IssueMerged); err != nil || s.moved != "31" {
		t.Errorf("the unnamed tracker moved %q err %v, want 31", s.moved, err)
	}
}
