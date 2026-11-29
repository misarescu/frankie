package flagd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/misarescu/frankie/internal/drivers"
)

// flagdServer answers OFREP evaluations like flagd v0.19: a flag's metadata
// with the revision it serves, FLAG_NOT_FOUND (404) for a flag it lacks.
type flagdServer struct {
	*httptest.Server
	mu        sync.Mutex
	revisions map[string]string // key -> revision served
	status    int               // answers every request with it when set
	body      string            // raw body when set
	asked     []string          // paths and bodies
}

func newFlagdServer(t *testing.T) *flagdServer {
	t.Helper()
	s := &flagdServer{revisions: map[string]string{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		s.asked = append(s.asked, r.Method+" "+r.URL.Path+" "+string(b))
		w.Header().Set("Content-Type", "application/json")
		if s.status != 0 {
			w.WriteHeader(s.status)
		}
		if s.body != "" {
			_, _ = io.WriteString(w, s.body)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/ofrep/v1/evaluate/flags/")
		rev, ok := s.revisions[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "errorCode": "FLAG_NOT_FOUND", "errorDetails": "flag '" + key + "' not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": true, "key": key, "reason": "TARGETING_MATCH", "variant": "on", "metadata": map[string]any{"frankieRevision": rev}})
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *flagdServer) serve(key, rev string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revisions[key] = rev
}

// M13, D160: the stage is ready once flagd serves every flag the deployment
// changed at the revision it set.
func TestStatus(t *testing.T) {
	srv := newFlagdServer(t)
	g := newGitopsRepo(initialFlags)
	d := newDriver(g)
	r := request(srv.URL+"/ofrep/v1", "new-ui", "beta-search")
	id := r.Deployment.ID.String()
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s

	status := func() drivers.Status {
		t.Helper()
		st, err := d.Status(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// flagd has not loaded the file yet.
	if st := status(); st.Phase != drivers.PhaseProgressing || !strings.Contains(st.Message, "beta-search") {
		t.Errorf("before flagd serves them = %+v, want progressing on the first flag", st)
	}
	srv.serve("beta-search", id+"/off")
	srv.serve("new-ui", "an-older-deployment/off")
	if st := status(); st.Phase != drivers.PhaseProgressing || st.Message != "flag new-ui is served at an-older-deployment/off" {
		t.Errorf("an older revision = %+v", st)
	}
	srv.serve("new-ui", id+"/off")
	if st := status(); st.Phase != drivers.PhaseReady {
		t.Errorf("both served = %+v", st)
	}

	// The request is OFREP's: a POST with a targeting key.
	if got := srv.asked[len(srv.asked)-1]; got != `POST /ofrep/v1/evaluate/flags/new-ui {"context":{"targetingKey":"frankie-status"}}` {
		t.Errorf("last request = %q", got)
	}

	// A promote changes what is expected.
	s, err = d.Promote(t.Context(), r, drivers.RolloutStep{Name: "full", Flag: "new-ui"})
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s
	if st := status(); st.Phase != drivers.PhaseProgressing || !strings.Contains(st.Message, "new-ui") {
		t.Errorf("after promote, flagd not yet serving it = %+v", st)
	}
	srv.serve("new-ui", id+"/full")
	if st := status(); st.Phase != drivers.PhaseReady {
		t.Errorf("after promote and load = %+v", st)
	}

	// After a rollback flagd serves neither flag any more.
	s, err = d.Rollback(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s
	if st := status(); st.Phase != drivers.PhaseProgressing || st.Message != "flag beta-search is still served" {
		t.Errorf("after rollback, still served = %+v", st)
	}
	srv.mu.Lock()
	clear(srv.revisions)
	srv.mu.Unlock()
	if st := status(); st.Phase != drivers.PhaseReady {
		t.Errorf("after rollback, no longer served = %+v", st)
	}
}

// A deployment that changed nothing waits for nothing.
func TestStatusWithoutFlags(t *testing.T) {
	srv := newFlagdServer(t)
	st, err := newDriver(newGitopsRepo(initialFlags)).Status(t.Context(), request(srv.URL+"/ofrep/v1"))
	if err != nil || st.Phase != drivers.PhaseReady || len(srv.asked) != 0 {
		t.Errorf("Status = %+v, %v, %d requests", st, err, len(srv.asked))
	}
}

// What flagd answers is quoted back only when it is a short revision; nothing
// else of a body reaches a message.
func TestStatusQuotesOnlySafeText(t *testing.T) {
	srv := newFlagdServer(t)
	r := request(srv.URL+"/ofrep/v1", "new-ui")
	r.Deployment.State = json.RawMessage(`{"flags":{"new-ui":{"revision":"d/off"}}}`)
	d := newDriver(newGitopsRepo(initialFlags))
	tests := []struct {
		name, body, want string
		status           int
	}{
		{"hostile revision", `{"metadata":{"frankieRevision":"x\n<script>alert(1)</script>"}}`, "flag new-ui is served at another revision", 0},
		{"long revision", `{"metadata":{"frankieRevision":"` + strings.Repeat("a", 200) + `"}}`, "flag new-ui is served at another revision", 0},
		{"no revision", `{"value":true,"metadata":{}}`, "flag new-ui: flagd reports no revision", 0},
		{"an error", `{"errorCode":"PARSE_ERROR","errorDetails":"secret detail"}`, "flag new-ui: flagd answered an error", 0},
		{"not json", `<html>secret</html>`, "flag new-ui: flagd did not answer JSON", 0},
		{"server error", `secret trace`, "flag new-ui: flagd answered 500", 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv.mu.Lock()
			srv.status, srv.body = tt.status, tt.body
			srv.mu.Unlock()
			st, err := d.Status(t.Context(), r)
			if err != nil || st.Phase != drivers.PhaseProgressing || st.Message != tt.want {
				t.Errorf("Status = %+v, %v; want progressing %q", st, err, tt.want)
			}
		})
	}
}

func TestStatusUnreachable(t *testing.T) {
	srv := newFlagdServer(t)
	r := request(srv.URL+"/ofrep/v1", "new-ui")
	r.Deployment.State = json.RawMessage(`{"flags":{"new-ui":{"revision":"d/off"}}}`)
	srv.Close()
	if _, err := newDriver(newGitopsRepo(initialFlags)).Status(t.Context(), r); err == nil {
		t.Error("an unreachable flagd is an error for the Activity to retry")
	}
}
