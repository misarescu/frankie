package activities

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/connectors/github"
)

// D169: the branch the control plane wrote is the run's work.
func TestAdoptBranch(t *testing.T) {
	_, in := readyIssue(t)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/"+in.Repo+"/git/ref/heads/agent/gc-1/change-roles" {
			_, _ = w.Write([]byte(`{"object":{"sha":"abc123"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	a := &Activities{GitHub: github.NewClient("pat", gh.URL), Log: quietLog()}
	env := activityEnv(a)

	v, err := env.ExecuteActivity(a.AdoptBranch, in, StartRunResult{Branch: "agent/gc-1/change-roles"})
	if err != nil {
		t.Fatal(err)
	}
	var got SessionResult
	if err := v.Get(&got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "succeeded" || got.Branch != "agent/gc-1/change-roles" || got.CommitSHA != "abc123" || !got.Pushed {
		t.Errorf("session = %+v", got)
	}

	// A branch that is gone fails the step, without a retry.
	if _, err := env.ExecuteActivity(a.AdoptBranch, in, StartRunResult{Branch: "agent/gc-1/other"}); err == nil || !strings.Contains(err.Error(), "is not in") {
		t.Errorf("err = %v", err)
	}
}
