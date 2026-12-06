package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M21, D277: measure sends the project and window with the token, writes the
// samples, and compare reads them back.
func TestMeasureAndCompare_M21(t *testing.T) {
	body := `[{"stepRunId":"s1","role":"coder","node":"n1","createdAt":"2026-12-07T10:00:00Z",
	  "podCreatedAt":"2026-12-07T10:00:02Z","podScheduledAt":"2026-12-07T10:00:32Z",
	  "podReadyAt":"2026-12-07T10:00:50Z","firstOutputAt":"2026-12-07T10:00:53Z","finishedAt":"2026-12-07T10:05:00Z"}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/metrics/steps" || r.URL.Query().Get("project") != "frk" || r.URL.Query().Get("since") != "2026-12-07T00:00:00Z" {
			http.Error(w, "bad request "+r.URL.String(), http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer frk_x" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	dir := t.TempDir()
	tok := filepath.Join(dir, "tok")
	if err := os.WriteFile(tok, []byte("frk_x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(dir, "a.json")
	var out bytes.Buffer
	args := []string{"measure", "--url", srv.URL, "--token-file", tok, "--project", "frk", "--since", "2026-12-07T00:00:00Z", "--out", a}
	if err := run(t.Context(), args, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1 agent steps", "schedule", "n1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := run(t.Context(), []string{"compare", "--before", a, "--after", a}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "not kept") || !strings.Contains(out.String(), "before 1 (n1), after 1 (n1)") {
		t.Errorf("compare output:\n%s", out.String())
	}
	if err := run(t.Context(), []string{"measure", "--url", srv.URL, "--token-file", tok, "--project", "other", "--since", "x"}, &out); err == nil {
		t.Error("a rejected request must fail")
	}
}
