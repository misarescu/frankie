package bitbucket

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func TestCreateRelease(t *testing.T) {
	const sha1 = "1111111111111111111111111111111111111111"
	const sha2 = "2222222222222222222222222222222222222222"
	created := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repositories/ws/app/refs/tags/v0.1.0":
			if !created {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":   "v0.1.0",
				"target": map[string]string{"hash": sha1},
				"links":  map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/src/v0.1.0"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repositories/ws/app/refs/tags":
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"links": map[string]any{"html": map[string]string{"href": "https://bitbucket.org/ws/app/src/v0.1.0"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("", "tok", "https://bitbucket.org", srv.URL)
	u, err := c.CreateRelease(t.Context(), "ws/app", domain.NewProviderRelease{Tag: "v0.1.0", SHA: sha1, Body: "notes"})
	if err != nil || u != "https://bitbucket.org/ws/app/src/v0.1.0" {
		t.Fatalf("CreateRelease = %q, %v", u, err)
	}
	u2, err := c.CreateRelease(t.Context(), "ws/app", domain.NewProviderRelease{Tag: "v0.1.0", SHA: sha1, Body: "notes"})
	if err != nil || u2 != u {
		t.Fatalf("CreateRelease(idempotent) = %q, %v", u2, err)
	}
	if _, err := c.CreateRelease(t.Context(), "ws/app", domain.NewProviderRelease{Tag: "v0.1.0", SHA: sha2}); !errors.Is(err, domain.ErrTagTaken) {
		t.Fatalf("CreateRelease(conflict) = %v, want ErrTagTaken", err)
	}
}
