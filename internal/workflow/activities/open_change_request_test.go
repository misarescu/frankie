package activities

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

func TestOpenChangeRequestIsIdempotent(t *testing.T) {
	st, in := readyIssue(t)
	posts := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":3,"html_url":"https://github.com/misarescu/Goodreads-Clone/pull/3","head":{"sha":"abc"}}`))
	}))
	defer gh.Close()
	a := &Activities{Store: st, GitHub: github.NewClient("pat", gh.URL), Log: quietLog()}
	env := activityEnv(a)
	var run StartRunResult
	v, err := env.ExecuteActivity(a.StartRun, in)
	if err != nil {
		t.Fatal(err)
	}
	_ = v.Get(&run)
	session := SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: "abc", Pushed: true}

	for i := range 2 {
		v, err := env.ExecuteActivity(a.OpenChangeRequest, in, run, session)
		if err != nil {
			t.Fatalf("OpenChangeRequest #%d: %v", i, err)
		}
		var url string
		if err := v.Get(&url); err != nil || url != "https://github.com/misarescu/Goodreads-Clone/pull/3" {
			t.Fatalf("url = %q, %v", url, err)
		}
	}
	crs, err := st.ListChangeRequestsForIssue(t.Context(), uuid.MustParse(in.IssueID))
	if err != nil || len(crs) != 1 || crs[0].Number != 3 || crs[0].Branch != run.Branch {
		t.Errorf("change requests = %+v, %v", crs, err)
	}
	if posts != 2 {
		t.Errorf("GitHub calls = %d", posts)
	}
}

// D231, D233: the change request of an issue on a tracker that keys its own
// issues names the tracker's key (scope and number, upper-cased) in its body;
// one on a git host does not.
func TestOpenChangeRequestNamesTheTrackerKey(t *testing.T) {
	for _, tt := range []struct {
		name string
		caps tracker.Capabilities
		want string
	}{{"own keys", tracker.Capabilities{OwnKeys: true}, "Tracker issue: FL-1"}, {"git host", tracker.Capabilities{}, ""}} {
		t.Run(tt.name, func(t *testing.T) {
			st, in := readyIssue(t)
			in.SourceNumber = 0
			var body string
			gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				body = req.Body
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"number":3,"html_url":"https://github.com/o/r/pull/3","head":{"sha":"abc"}}`))
			}))
			defer gh.Close()
			a := &Activities{Store: st, GitHub: github.NewClient("pat", gh.URL), Log: quietLog(),
				Trackers: trackertest.Resolver{Tracker: trackertest.Base{ScopeName: "fl", Caps: tt.caps}}}
			env := activityEnv(a)
			var run StartRunResult
			v, err := env.ExecuteActivity(a.StartRun, in)
			if err != nil {
				t.Fatal(err)
			}
			_ = v.Get(&run)
			session := SessionResult{Status: "succeeded", Branch: run.Branch, CommitSHA: "abc", Pushed: true}
			if _, err := env.ExecuteActivity(a.OpenChangeRequest, in, run, session); err != nil {
				t.Fatal(err)
			}
			if tt.want == "" {
				if strings.Contains(body, "Tracker issue") {
					t.Errorf("body names a tracker key:\n%s", body)
				}
				return
			}
			if !strings.Contains(body, tt.want) || strings.Contains(body, "Closes") {
				t.Errorf("body = %q, want it to name %q and not close", body, tt.want)
			}
		})
	}
}
