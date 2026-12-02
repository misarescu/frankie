package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/domain"
)

func TestOpenPullRequest(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":9,"html_url":"https://github.com/o/r/pull/9","head":{"sha":"abc"}}`))
	}))
	defer srv.Close()
	pr, err := NewClient("pat", srv.URL).OpenPullRequest(t.Context(), "o/r", "agent/gc-1/x", "main", "gc-1: title", "body")
	if err != nil || pr.Number != 9 || pr.Head != "abc" {
		t.Fatalf("pr = %+v, %v", pr, err)
	}
	if got["head"] != "agent/gc-1/x" || got["base"] != "main" || got["title"] != "gc-1: title" {
		t.Errorf("request = %v", got)
	}
}

// A retried Activity finds the PR it opened before.
func TestOpenPullRequestReturnsExisting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Validation Failed","errors":[{"message":"A pull request already exists for o:agent/gc-1/x."}]}`))
			return
		}
		if r.URL.Query().Get("head") != "o:agent/gc-1/x" {
			http.Error(w, "bad head filter", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`[{"number":9,"html_url":"https://github.com/o/r/pull/9","head":{"sha":"abc"}}]`))
	}))
	defer srv.Close()
	pr, err := NewClient("pat", srv.URL).OpenPullRequest(t.Context(), "o/r", "agent/gc-1/x", "main", "t", "b")
	if err != nil || pr.Number != 9 {
		t.Fatalf("pr = %+v, %v", pr, err)
	}
}

func TestStatusErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := NewClient("bad", srv.URL).ListLabeledIssues(t.Context(), "o/r", "factory")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v", err)
	}
}

func TestResolveRef(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/commits/main" || r.Header.Get("Accept") != "application/vnd.github.sha" {
			http.Error(w, "unexpected request "+r.URL.String(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("0123456789abcdef0123456789abcdef01234567\n"))
	}))
	defer srv.Close()
	sha, err := NewClient("pat", srv.URL).ResolveRef(t.Context(), "o/r", "main")
	if err != nil || sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("ResolveRef = %q, %v", sha, err)
	}
}

func TestFileAt(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantFound bool
		wantErr   bool
	}{
		{"present", http.StatusOK, "[tools]\n", true, false},
		{"absent", http.StatusNotFound, `{"message":"Not Found"}`, false, false},
		{"server error is not absence", http.StatusBadGateway, "oops", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/o/r/contents/.factory/config.yaml" || r.URL.Query().Get("ref") != "abc" ||
					r.Header.Get("Accept") != "application/vnd.github.raw+json" {
					http.Error(w, "unexpected request "+r.URL.String(), http.StatusBadRequest)
					return
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			got, found, err := noRetries(NewClient("pat", srv.URL)).FileAt(t.Context(), "o/r", ".factory/config.yaml", "abc")
			if (err != nil) != tt.wantErr || found != tt.wantFound {
				t.Fatalf("FileAt = %q, %v, %v", got, found, err)
			}
			if found && string(got) != tt.body {
				t.Errorf("content = %q", got)
			}
		})
	}
}

func TestBranchHead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/git/ref/heads/agent/gc-2/add-health":
			_, _ = w.Write([]byte(`{"ref":"refs/heads/agent/gc-2/add-health","object":{"sha":"15d3b56dc87b1d230a78cc373b793a9307ad9422","type":"commit"}}`))
		case "/repos/o/r/git/ref/heads/agent/gc-9/missing":
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		default:
			http.Error(w, "boom", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	c := noRetries(NewClient("pat", srv.URL))
	if sha, found, err := c.BranchHead(t.Context(), "o/r", "agent/gc-2/add-health"); err != nil || !found || sha != "15d3b56dc87b1d230a78cc373b793a9307ad9422" {
		t.Errorf("existing branch: %q %v %v", sha, found, err)
	}
	if _, found, err := c.BranchHead(t.Context(), "o/r", "agent/gc-9/missing"); err != nil || found {
		t.Errorf("missing branch: found %v, err %v", found, err)
	}
	if _, _, err := c.BranchHead(t.Context(), "o/r", "agent/gc-1/other"); err == nil {
		t.Error("server error reported as absence")
	}
}

func TestComparePages(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath()+"?"+r.URL.RawQuery)
		files := []ChangedFile{}
		n := 100
		if r.URL.Query().Get("page") == "2" {
			n = 1
		}
		for i := range n {
			files = append(files, ChangedFile{Filename: fmt.Sprintf("f%d.go", i), Status: "modified", Patch: "+x"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
	}))
	defer srv.Close()
	files, complete, err := NewClient("pat", srv.URL).Compare(t.Context(), "o/r", "abc", "agent/gc-1/x")
	if err != nil || !complete || len(files) != 101 {
		t.Fatalf("files %d, complete %v, err %v", len(files), complete, err)
	}
	if paths[0] != "/repos/o/r/compare/abc...agent/gc-1/x?page=1&per_page=100" || len(paths) != 2 {
		t.Errorf("requests = %v", paths)
	}
}

func TestCompareTooManyFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		files := make([]ChangedFile, 100)
		_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
	}))
	defer srv.Close()
	files, complete, err := NewClient("pat", srv.URL).Compare(t.Context(), "o/r", "a", "b")
	if err != nil || complete || len(files) != 3000 {
		t.Fatalf("files %d, complete %v, err %v", len(files), complete, err)
	}
}

func TestListFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/git/trees/abc" || r.URL.Query().Get("recursive") != "1" {
			t.Errorf("request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"tree":[{"path":"go.mod","type":"blob"},{"path":"web","type":"tree"},{"path":"web/bun.lock","type":"blob"}],"truncated":false}`))
	}))
	defer srv.Close()
	paths, complete, err := NewClient("pat", srv.URL).ListFiles(t.Context(), "o/r", "abc")
	if err != nil || !complete || len(paths) != 2 || paths[1] != "web/bun.lock" {
		t.Fatalf("paths %v, complete %v, err %v", paths, complete, err)
	}
}

func TestChangeRequestStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls/1":
			_, _ = w.Write([]byte(`{"state":"open","merged":false}`))
		case "/repos/o/r/pulls/2":
			_, _ = w.Write([]byte(`{"state":"closed","merged":true}`))
		case "/repos/o/r/pulls/3":
			_, _ = w.Write([]byte(`{"state":"closed","merged":false}`))
		case "/repos/o/r/pulls/4":
			_, _ = w.Write([]byte(`{"state":"weird"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient("pat", srv.URL)
	for n, want := range map[int]domain.ChangeRequestStatus{1: domain.ChangeRequestOpen, 2: domain.ChangeRequestMerged, 3: domain.ChangeRequestClosed} {
		if got, err := c.ChangeRequestStatus(t.Context(), "o/r", n); err != nil || got != want {
			t.Errorf("#%d = %q, %v; want %q", n, got, err, want)
		}
	}
	for _, n := range []int{4, 5} {
		if _, err := c.ChangeRequestStatus(t.Context(), "o/r", n); err == nil {
			t.Errorf("#%d: no error", n)
		}
	}
}

// failingTransport fails its first `fail` requests with err, then sends.
type failingTransport struct {
	fail  int
	err   error
	calls int
}

func (f *failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	if f.calls <= f.fail {
		return nil, f.err
	}
	return http.DefaultTransport.RoundTrip(r)
}

func retryingClient(url string, rt http.RoundTripper) *Client {
	c := NewClient("pat", url)
	c.http = &http.Client{Transport: rt}
	c.retry = transient.Policy{Min: time.Millisecond, Max: time.Millisecond, ReadWindow: 3 * time.Millisecond, WriteWindow: 3 * time.Millisecond}
	return c
}

// M5.2: a request that never reached GitHub (DNS, refused connection) is
// retried, so a short network outage does not fail a run; one that may have
// reached it is not, so a write is never sent twice.
func TestClientRetriesRequestsThatNeverReachedGitHub(t *testing.T) {
	dnsErr := &net.DNSError{Err: "server misbehaving", Name: "api.github.com", Server: "10.43.0.10:53"}
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	readErr := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	for name, tt := range map[string]struct {
		fail      int
		err       error
		wantCalls int
		wantOK    bool
	}{
		"dns failure then success": {fail: 2, err: dnsErr, wantCalls: 3, wantOK: true},
		"refused then success":     {fail: 1, err: dialErr, wantCalls: 2, wantOK: true},
		"dns failure throughout":   {fail: 10, err: dnsErr, wantCalls: 4},
		"reset after sending":      {fail: 1, err: readErr, wantCalls: 1},
		"other error":              {fail: 1, err: errors.New("tls: bad certificate"), wantCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(b))
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"number":9,"html_url":"u","head":{"sha":"abc"}}`))
			}))
			defer srv.Close()
			rt := &failingTransport{fail: tt.fail, err: tt.err}
			_, err := retryingClient(srv.URL, rt).OpenPullRequest(t.Context(), "o/r", "agent/gc-1/x", "main", "t", "b")
			if (err == nil) != tt.wantOK {
				t.Fatalf("err = %v, want ok %v", err, tt.wantOK)
			}
			if rt.calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", rt.calls, tt.wantCalls)
			}
			// The body is sent whole on the attempt that gets through.
			if tt.wantOK && (len(bodies) != 1 || !strings.Contains(bodies[0], `"head":"agent/gc-1/x"`)) {
				t.Errorf("bodies = %q", bodies)
			}
		})
	}
}

func TestClientStopsRetryingWhenCanceled(t *testing.T) {
	rt := &failingTransport{fail: 10, err: &net.DNSError{Err: "no such host", Name: "api.github.com"}}
	c := retryingClient("http://api.invalid", rt)
	c.retry = transient.Policy{Min: time.Hour, ReadWindow: 2 * time.Hour}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.ResolveRef(ctx, "o/r", "main"); err == nil {
		t.Fatal("resolved without GitHub")
	}
	if rt.calls != 1 {
		t.Errorf("calls = %d, want 1", rt.calls)
	}
}

// noRetries makes c fail on the first transient error, for tests of what a
// server error means to a caller.
func noRetries(c *Client) *Client {
	c.retry = transient.Policy{Min: time.Hour, ReadWindow: time.Millisecond, WriteWindow: time.Millisecond}
	return c
}

// instantWaits makes c wait without sleeping and records each wait.
func instantWaits(c *Client) (*Client, *[]time.Duration) {
	var waits []time.Duration
	c.retry = transient.Policy{After: func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}}
	return c, &waits
}

// A host's passing 5xx does not fail a read.
func TestClientRetriesServerErrorsOfReads(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("abc123\n"))
	}))
	defer srv.Close()
	c, waits := instantWaits(NewClient("pat", srv.URL))
	sha, err := c.ResolveRef(t.Context(), "o/r", "main")
	if err != nil || sha != "abc123" || calls != 3 {
		t.Fatalf("sha = %q, err = %v, calls = %d", sha, err, calls)
	}
	if len(*waits) != 2 || (*waits)[0] != time.Second || (*waits)[1] != 2*time.Second {
		t.Errorf("waits = %v, want 1s then 2s", *waits)
	}
}

// An answer that is not transient (a revoked token, a missing object, a plain
// 403) fails at once.
func TestClientDoesNotRetryAnswers(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusForbidden} {
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			http.Error(w, "no", status)
		}))
		c, waits := instantWaits(NewClient("pat", srv.URL))
		if _, err := c.ResolveRef(t.Context(), "o/r", "main"); err == nil || calls != 1 || len(*waits) != 0 {
			t.Errorf("status %d: err = %v, calls = %d, waits = %v", status, err, calls, *waits)
		}
		srv.Close()
	}
}

// A rate limit's Retry-After is honored, for a write too: the host refused it
// before it ran.
func TestClientHonorsRetryAfter(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls == 1 {
			w.Header().Set("Retry-After", "17")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if calls == 2 {
			http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":9,"html_url":"u","head":{"sha":"abc"}}`))
	}))
	defer srv.Close()
	c, waits := instantWaits(NewClient("pat", srv.URL))
	if _, err := c.OpenPullRequest(t.Context(), "o/r", "agent/gc-1/x", "main", "t", "b"); err != nil || calls != 3 {
		t.Fatalf("err = %v, calls = %d", err, calls)
	}
	if len(*waits) != 2 || (*waits)[0] != 17*time.Second || (*waits)[1] != time.Minute {
		t.Errorf("waits = %v, want 17s (Retry-After) then 1m (secondary rate limit without one)", *waits)
	}
}

// A read gives up with the host's error once its window is spent.
func TestClientGivesUpAfterItsWindow(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c, waits := instantWaits(NewClient("pat", srv.URL))
	_, err := c.ResolveRef(t.Context(), "o/r", "main")
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusServiceUnavailable {
		t.Fatalf("err = %v", err)
	}
	// 1s + 2s + 4s + 8s + 16s = 31s fits the minute; the next, 30s, does not.
	if calls != 6 || len(*waits) != 5 {
		t.Errorf("calls = %d, waits = %v", calls, *waits)
	}
}

// Creating a PR is not repeated blindly after a 5xx: the PR the first call
// created is found, not duplicated.
func TestOpenPullRequestAfterServerErrorFindsTheCreatedOne(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusBadGateway) // it did create the PR
			return
		}
		_, _ = w.Write([]byte(`[{"number":131,"html_url":"https://github.com/o/r/pull/131","head":{"sha":"abc"}}]`))
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("pat", srv.URL))
	pr, err := c.OpenPullRequest(t.Context(), "o/r", "agent/gc-1/x", "main", "t", "b")
	if err != nil || pr.Number != 131 || posts != 1 {
		t.Fatalf("pr = %+v, err = %v, posts = %d", pr, err, posts)
	}
}

// A 5xx that did not create the PR is followed by a second creation.
func TestOpenPullRequestAfterServerErrorCreatesAgain(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case posts == 0:
			posts++
			w.WriteHeader(http.StatusInternalServerError)
		default:
			posts++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"number":9,"html_url":"u","head":{"sha":"abc"}}`))
		}
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("pat", srv.URL))
	pr, err := c.OpenPullRequest(t.Context(), "o/r", "agent/gc-1/x", "main", "t", "b")
	if err != nil || pr.Number != 9 || posts != 2 {
		t.Fatalf("pr = %+v, err = %v, posts = %d", pr, err, posts)
	}
}

// Other writes (an issue, a comment) are not repeated after a 5xx: nothing
// says whether the first created one.
func TestClientDoesNotRepeatWritesThatMayHaveRun(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, _ := instantWaits(NewClient("pat", srv.URL))
	if err := c.do(t.Context(), http.MethodPost, "/repos/o/r/issues", map[string]string{"title": "t"}, nil); err == nil || calls != 1 {
		t.Errorf("err = %v, calls = %d, want one failed call", err, calls)
	}
}
