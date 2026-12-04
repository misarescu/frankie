package jira

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

const issueJSON = `{"id":"10042","key":"FS-12","fields":{
	"summary":"Add login","reporter":{"displayName":"Ann"},"labels":["factory"],
	"issuetype":{"id":"10001","name":"Story","subtask":false,"hierarchyLevel":0},
	"status":{"name":"To Do","statusCategory":{"key":"new"}},
	"updated":"2026-12-04T10:15:30.123+0100","project":{"key":"FS"},
	"description":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"Body **x**"}]}]},
	"subtasks":[{"id":"1"},{"id":"2"}],
	"issuelinks":[
		{"type":{"name":"Blocks"},"inwardIssue":{"id":"7","key":"FS-7","fields":{"status":{"statusCategory":{"key":"indeterminate"}}}}},
		{"type":{"name":"Blocks"},"inwardIssue":{"id":"8","key":"FS-8","fields":{"status":{"statusCategory":{"key":"done"}}}}},
		{"type":{"name":"Blocks"},"outwardIssue":{"id":"9","key":"FS-9","fields":{"status":{"statusCategory":{"key":"new"}}}}},
		{"type":{"name":"Relates"},"inwardIssue":{"id":"6","key":"FS-6","fields":{"status":{"statusCategory":{"key":"new"}}}}}]}}`

func TestGetMapsIssue(t *testing.T) {
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/issue/10042" {
			t.Errorf("path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(issueJSON))
	}))
	got, err := tr.Get(t.Context(), "jira:10042")
	if err != nil {
		t.Fatal(err)
	}
	updated := time.Date(2026, 12, 4, 9, 15, 30, 123e6, time.UTC)
	want := domain.ExternalIssue{
		Ref: "jira:10042", Scope: "FS", Number: 12, Key: "FS-12", URL: tr.c.site + "/browse/FS-12",
		Title: "Add login", Body: `Body \*\*x\*\*`, Author: "Ann", Labels: []string{"factory", "story"},
		SourceType: "Story", Open: true, UpdatedAt: updated, SubIssues: 2, OpenBlockers: 1,
	}
	if !got.UpdatedAt.Equal(updated) {
		t.Errorf("UpdatedAt = %v", got.UpdatedAt)
	}
	got.UpdatedAt, want.UpdatedAt = time.Time{}, time.Time{}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if typ, ok := domain.SourceIssueType(got); !ok || typ != domain.IssueStory {
		t.Errorf("source type = %v %v", typ, ok)
	}
}

func TestGetTypeLabelNotRepeated(t *testing.T) {
	body := strings.Replace(issueJSON, `"labels":["factory"]`, `"labels":["Story"]`, 1)
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
	got, err := tr.Get(t.Context(), "jira:10042")
	if err != nil || len(got.Labels) != 1 {
		t.Errorf("labels = %v, %v", got.Labels, err)
	}
}

func TestGetGoneAndBadRefs(t *testing.T) {
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"errorMessages":["Issue does not exist"]}`))
	}))
	if _, err := tr.Get(t.Context(), "jira:1"); !errors.Is(err, domain.ErrExternalIssueGone) {
		t.Errorf("err = %v, want gone", err)
	}
	for _, ref := range []string{"", "jira:", "10042", "linear:1", "jira:1/../2"} {
		if _, err := tr.Get(t.Context(), ref); err == nil || errors.Is(err, domain.ErrExternalIssueGone) {
			t.Errorf("ref %q: err = %v", ref, err)
		}
	}
}

func TestEpicSubIssuesAreCounted(t *testing.T) {
	var counted string
	epic := strings.Replace(issueJSON, `"hierarchyLevel":0`, `"hierarchyLevel":1`, 1)
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/api/3/search/approximate-count" {
			var b struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			counted = b.JQL
			_, _ = w.Write([]byte(`{"count":5}`))
			return
		}
		_, _ = w.Write([]byte(epic))
	}))
	got, err := tr.Get(t.Context(), "jira:10042")
	if err != nil || got.SubIssues != 5 || counted != `parent = "FS-12"` {
		t.Errorf("SubIssues %d, jql %q, err %v", got.SubIssues, counted, err)
	}
}

func TestEpicCountFailureFallsBackToSubtasks(t *testing.T) {
	epic := strings.Replace(issueJSON, `"hierarchyLevel":0`, `"hierarchyLevel":1`, 1)
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "search") {
			w.WriteHeader(400)
			return
		}
		_, _ = w.Write([]byte(epic))
	}))
	if got, err := tr.Get(t.Context(), "jira:10042"); err != nil || got.SubIssues != 2 {
		t.Errorf("SubIssues %d, err %v", got.SubIssues, err)
	}
}

func TestListQueries(t *testing.T) {
	tests := []struct {
		name string
		q    tracker.Query
		jql  string
	}{
		{"label", tracker.Query{Label: "factory"}, `project = "FS" AND statusCategory != Done AND labels = "factory"`},
		{"label with quote", tracker.Query{Label: `a"b`}, `project = "FS" AND statusCategory != Done AND labels = "a\"b"`},
		{"filter replaces label", tracker.Query{Label: "factory", Filter: `component = "api"`}, `project = "FS" AND statusCategory != Done AND (component = "api")`},
		{"none", tracker.Query{}, `project = "FS" AND statusCategory != Done`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var jql string
			tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b struct{ JQL string }
				_ = json.NewDecoder(r.Body).Decode(&b)
				jql = b.JQL
				_, _ = w.Write([]byte(`{"issues":[]}`))
			}))
			if _, err := tr.List(t.Context(), tt.q); err != nil || jql != tt.jql {
				t.Errorf("jql %q, err %v, want %q", jql, err, tt.jql)
			}
		})
	}
}

func TestListPagesByToken(t *testing.T) {
	var tokens []string
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/search/jql" {
			t.Errorf("path %s", r.URL.Path)
		}
		var b struct {
			Token  string   `json:"nextPageToken"`
			Fields []string `json:"fields"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		tokens = append(tokens, b.Token)
		switch b.Token {
		case "":
			_, _ = w.Write([]byte(`{"issues":[` + issueJSON + `],"nextPageToken":"p2"}`))
		default:
			_, _ = w.Write([]byte(`{"issues":[` + strings.Replace(issueJSON, `"id":"10042","key":"FS-12"`, `"id":"10043","key":"FS-13"`, 1) + `],"isLast":true}`))
		}
	}))
	got, err := tr.List(t.Context(), tracker.Query{Label: "factory"})
	if err != nil || len(got) != 2 || got[1].Key != "FS-13" || fmt.Sprint(tokens) != "[ p2]" {
		t.Errorf("got %d issues, tokens %q, err %v", len(got), tokens, err)
	}
}

func TestListStopsOnRepeatedToken(t *testing.T) {
	var calls int
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"issues":[],"nextPageToken":"same"}`))
	}))
	if _, err := tr.List(t.Context(), tracker.Query{}); err != nil || calls != 2 {
		t.Errorf("calls %d, err %v", calls, err)
	}
}

func TestChildrenSearchesByParent(t *testing.T) {
	var jql string
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct{ JQL string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		jql = b.JQL
		_, _ = w.Write([]byte(`{"issues":[` + issueJSON + `]}`))
	}))
	got, err := tr.Children(t.Context(), domain.ExternalIssue{Ref: "jira:1", Key: "FS-1"})
	if err != nil || len(got) != 1 || jql != `parent = "FS-1"` {
		t.Errorf("got %d, jql %q, err %v", len(got), jql, err)
	}
}

func TestBlockedByReadsLinkedIssues(t *testing.T) {
	var jql string
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/rest/api/3/issue/") {
			_, _ = w.Write([]byte(issueJSON))
			return
		}
		var b struct{ JQL string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		jql = b.JQL
		_, _ = w.Write([]byte(`{"issues":[]}`))
	}))
	if _, err := tr.BlockedBy(t.Context(), domain.ExternalIssue{Ref: "jira:10042"}); err != nil {
		t.Fatal(err)
	}
	if jql != `key in ("FS-7","FS-8")` {
		t.Errorf("jql = %q", jql)
	}
}

func TestBlockedByWithoutLinksMakesNoSearch(t *testing.T) {
	plain := strings.Replace(issueJSON, `"issuelinks":[`, `"issuelinks":[],"x":[`, 1)
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "search") {
			t.Error("searched without blockers")
		}
		_, _ = w.Write([]byte(plain))
	}))
	if got, err := tr.BlockedBy(t.Context(), domain.ExternalIssue{Ref: "jira:10042"}); err != nil || got != nil {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestCommentWritesADF(t *testing.T) {
	var body struct {
		Body struct {
			Type    string `json:"type"`
			Version int    `json:"version"`
		} `json:"body"`
	}
	var path string
	tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(201)
	}))
	if err := tr.Comment(t.Context(), "jira:10042", "Merged **now**"); err != nil {
		t.Fatal(err)
	}
	if path != "/rest/api/3/issue/10042/comment" || body.Body.Type != "doc" || body.Body.Version != 1 {
		t.Errorf("path %s body %+v", path, body)
	}
}

func TestUpdateIssueBody(t *testing.T) {
	stamp := time.Date(2026, 12, 4, 9, 15, 30, 123e6, time.UTC)
	tests := []struct {
		name      string
		ifUpdated time.Time
		wantPut   bool
		wantErr   error
	}{
		{"unchanged", stamp, true, nil},
		{"unchecked", time.Time{}, true, nil},
		{"changed since", stamp.Add(-time.Second), false, domain.ErrIssueChanged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var put map[string]any
			tr := testTracker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "PUT" {
					_ = json.NewDecoder(r.Body).Decode(&put)
					w.WriteHeader(204)
					return
				}
				_, _ = w.Write([]byte(issueJSON))
			}))
			got, err := tr.UpdateIssueBody(t.Context(), "jira:10042", "New body", tt.ifUpdated)
			if !errors.Is(err, tt.wantErr) || (put != nil) != tt.wantPut {
				t.Fatalf("err %v, put %v", err, put)
			}
			if tt.wantErr != nil {
				var ce *domain.IssueChangedError
				if !errors.As(err, &ce) || ce.Newer.Key != "FS-12" {
					t.Errorf("err = %#v", err)
				}
			} else if got.Key != "FS-12" {
				t.Errorf("returned %+v", got)
			}
		})
	}
}

// createServer fakes the calls CreateIssue makes and records the writes.
type createServer struct {
	t          *testing.T
	types      string
	parent     string // JSON of the parent issue, when read
	createFail int    // status of the first POST /issue, 0 for success
	linkFail   bool
	created    []map[string]any
	links      []map[string]any
}

func (s *createServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == "GET" && r.URL.Path == "/rest/api/3/project/FS":
		_, _ = fmt.Fprintf(w, `{"issueTypes":%s}`, s.types)
	case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/20":
		_, _ = w.Write([]byte(s.parent))
	case r.Method == "POST" && r.URL.Path == "/rest/api/3/issue":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		s.created = append(s.created, b["fields"].(map[string]any))
		if s.createFail != 0 && len(s.created) == 1 {
			w.WriteHeader(s.createFail)
			_, _ = io.WriteString(w, `{"errors":{"parent":"not allowed"}}`)
			return
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"10042","key":"FS-12"}`))
	case r.Method == "POST" && r.URL.Path == "/rest/api/3/issueLink":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		s.links = append(s.links, b)
		if s.linkFail {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(201)
	case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/10042":
		_, _ = w.Write([]byte(issueJSON))
	default:
		s.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}
}

const projectTypes = `[
	{"id":"1","name":"Epic","subtask":false,"hierarchyLevel":1},
	{"id":"2","name":"Story","subtask":false,"hierarchyLevel":0},
	{"id":"3","name":"Task","subtask":false,"hierarchyLevel":0},
	{"id":"4","name":"Bug","subtask":false,"hierarchyLevel":0},
	{"id":"5","name":"Subtask","subtask":true,"hierarchyLevel":-1}]`

const (
	epicParent = `{"id":"20","key":"FS-20","fields":{"issuetype":{"id":"1","name":"Epic","hierarchyLevel":1}}}`
	taskParent = `{"id":"20","key":"FS-20","fields":{"issuetype":{"id":"3","name":"Task","hierarchyLevel":0}}}`
	subParent  = `{"id":"20","key":"FS-20","fields":{"issuetype":{"id":"5","name":"Subtask","subtask":true,"hierarchyLevel":-1}}}`
)

func TestCreateIssueTypes(t *testing.T) {
	tests := []struct {
		name     string
		types    string
		in       domain.NewExternalIssue
		parent   string
		wantType string
		labels   []string
		wantPar  string
	}{
		{"task by default", projectTypes, domain.NewExternalIssue{Title: "t", Body: "b"}, "", "3", nil, ""},
		{"the generic type writes no label (frk M19)", projectTypes, domain.NewExternalIssue{Title: "t", Type: domain.IssueGeneric, Labels: []string{"factory"}}, "", "3", []string{"factory"}, ""},
		{"bug", projectTypes, domain.NewExternalIssue{Title: "t", Type: domain.IssueBug}, "", "4", []string{"bug"}, ""},
		{"epic", projectTypes, domain.NewExternalIssue{Title: "t", Type: domain.IssueEpic, Labels: []string{"two words"}}, "", "1", []string{"two-words", "epic"}, ""},
		{"story is a task, labelled", projectTypes, domain.NewExternalIssue{Title: "t", Type: domain.IssueStory}, "", "3", []string{"story"}, ""},
		{"child of an epic is a standard issue", projectTypes, domain.NewExternalIssue{Title: "t", Type: domain.IssueTask, ParentRef: "jira:20"}, epicParent, "3", []string{"task"}, "20"},
		{"child of a task is a sub-task", projectTypes, domain.NewExternalIssue{Title: "t", ParentRef: "jira:20"}, taskParent, "5", nil, "20"},
		{"no Task type falls back to the first standard type", `[{"id":"9","name":"Work","subtask":false,"hierarchyLevel":0}]`, domain.NewExternalIssue{Title: "t"}, "", "9", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &createServer{t: t, types: tt.types, parent: tt.parent}
			tr := testTracker(t, s)
			got, err := tr.CreateIssue(t.Context(), tt.in)
			if err != nil || got.Key != "FS-12" {
				t.Fatalf("got %+v, %v", got, err)
			}
			f := s.created[0]
			if id := f["issuetype"].(map[string]any)["id"]; id != tt.wantType {
				t.Errorf("issue type %v, want %s", id, tt.wantType)
			}
			if f["project"].(map[string]any)["key"] != "FS" || f["summary"] != "t" {
				t.Errorf("fields = %v", f)
			}
			if fmt.Sprint(f["labels"]) != fmt.Sprint(anySlice(tt.labels)) && (tt.labels != nil || f["labels"] != nil) {
				t.Errorf("labels = %v, want %v", f["labels"], tt.labels)
			}
			par, _ := f["parent"].(map[string]any)
			if tt.wantPar == "" && par != nil || tt.wantPar != "" && par["id"] != tt.wantPar {
				t.Errorf("parent = %v, want %q", par, tt.wantPar)
			}
		})
	}
}

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func TestCreateIssueWritesBody(t *testing.T) {
	s := &createServer{t: t, types: projectTypes}
	if _, err := testTracker(t, s).CreateIssue(t.Context(), domain.NewExternalIssue{Title: "t", Body: "# Hi"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.created[0]["description"].(map[string]any); d["type"] != "doc" {
		t.Errorf("description = %v", s.created[0]["description"])
	}
}

func TestCreateIssueLinksBlockers(t *testing.T) {
	s := &createServer{t: t, types: projectTypes}
	_, err := testTracker(t, s).CreateIssue(t.Context(), domain.NewExternalIssue{Title: "t", BlockedBy: []string{"jira:7", "jira:8"}})
	if err != nil || len(s.links) != 2 {
		t.Fatalf("links %v, err %v", s.links, err)
	}
	l := s.links[0]
	if l["type"].(map[string]any)["name"] != "Blocks" || l["inwardIssue"].(map[string]any)["id"] != "7" || l["outwardIssue"].(map[string]any)["id"] != "10042" {
		t.Errorf("link = %v", l)
	}
}

func TestCreateIssuePartialFailures(t *testing.T) {
	tests := []struct {
		name string
		s    *createServer
		in   domain.NewExternalIssue
		want error
		wPar bool
	}{
		{"blocker link fails", &createServer{types: projectTypes, linkFail: true}, domain.NewExternalIssue{Title: "t", BlockedBy: []string{"jira:7"}}, nil, false},
		{"no sub-task type for a task parent", &createServer{types: `[{"id":"3","name":"Task","hierarchyLevel":0}]`, parent: taskParent}, domain.NewExternalIssue{Title: "t", ParentRef: "jira:20"}, domain.ErrIssueRelationUnsupported, false},
		{"parent is a sub-task", &createServer{types: projectTypes, parent: subParent}, domain.NewExternalIssue{Title: "t", ParentRef: "jira:20"}, domain.ErrIssueRelationUnsupported, false},
		{"project refuses the parent", &createServer{types: projectTypes, parent: epicParent, createFail: 400}, domain.NewExternalIssue{Title: "t", ParentRef: "jira:20"}, domain.ErrIssueRelationUnsupported, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.s.t = t
			got, err := testTracker(t, tt.s).CreateIssue(t.Context(), tt.in)
			var pe *domain.PartialIssueError
			if !errors.As(err, &pe) || pe.Issue.Key != "FS-12" || got.Key != "FS-12" {
				t.Fatalf("err = %v, issue %+v", err, got)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if tt.wPar {
				c := tt.s.created
				if len(c) != 2 || c[0]["parent"] == nil || c[1]["parent"] != nil {
					t.Errorf("a refused parent should be retried without it: %v", c)
				}
			}
		})
	}
}

func TestCreateIssueFailureIsAnError(t *testing.T) {
	s := &createServer{t: t, types: projectTypes, createFail: 400}
	if _, err := testTracker(t, s).CreateIssue(t.Context(), domain.NewExternalIssue{Title: "t"}); !isStatus(err, 400) {
		t.Errorf("err = %v", err)
	}
	if _, err := testTracker(t, s).CreateIssue(t.Context(), domain.NewExternalIssue{Title: " "}); err == nil {
		t.Error("an untitled issue should be refused")
	}
}
