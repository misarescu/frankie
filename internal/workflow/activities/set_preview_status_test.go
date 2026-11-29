package activities

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/connectors/bitbucket"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/domain"
)

// D151, D158: the check's result is the frankie/preview commit status of the
// head, linking to the run when the web address is known, else to the preview.
func TestSetPreviewStatus(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/misarescu/Goodreads-Clone/statuses/"+outsideHead {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	a := &Activities{GitHub: github.NewClient("pat", srv.URL), Log: quietLog(), PublicURL: "https://frankie.example.org/"}
	req := PreviewStatusRequest{Repo: "misarescu/Goodreads-Clone", SHA: outsideHead, State: domain.CheckSuccess, Description: "219 tests passed",
		RunID: "run-1", PreviewURL: "http://previews.example/pr-7"}
	if _, err := activityEnv(a).ExecuteActivity(a.SetPreviewStatus, req); err != nil {
		t.Fatal(err)
	}
	if got["context"] != "frankie/preview" || got["state"] != "success" || got["description"] != "219 tests passed" || got["target_url"] != "https://frankie.example.org/runs/run-1" {
		t.Errorf("sent %v", got)
	}

	a.PublicURL = ""
	if _, err := activityEnv(a).ExecuteActivity(a.SetPreviewStatus, req); err != nil {
		t.Fatal(err)
	}
	if got["target_url"] != "http://previews.example/pr-7" {
		t.Errorf("without a web address: %v", got)
	}
}

// A provider that has no commit statuses is not asked again.
func TestSetPreviewStatusUnsupported(t *testing.T) {
	a := &Activities{GitHub: bitbucket.NewClient("", "tok", "https://bitbucket.org", "http://unused"), Log: quietLog()}
	_, err := activityEnv(a).ExecuteActivity(a.SetPreviewStatus, PreviewStatusRequest{Repo: "ws/app", SHA: outsideHead, State: domain.CheckPending})
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || !app.NonRetryable() {
		t.Errorf("err = %v; want a non-retryable application error", err)
	}
}
