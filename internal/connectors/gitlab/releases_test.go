package gitlab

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
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/projects/acme%2Fapp/releases/v1.0.0":
			if !created {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.0",
				"commit":   map[string]string{"id": sha1},
				"_links":   map[string]string{"self": "https://gitlab.com/acme/app/-/releases/v1.0.0"},
			})
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/projects/acme%2Fapp/releases":
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"_links": map[string]string{"self": "https://gitlab.com/acme/app/-/releases/v1.0.0"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient("tok", "https://gitlab.com", srv.URL)
	u, err := c.CreateRelease(t.Context(), "acme/app", domain.NewProviderRelease{Tag: "v1.0.0", SHA: sha1, Body: "init"})
	if err != nil || u != "https://gitlab.com/acme/app/-/releases/v1.0.0" {
		t.Fatalf("CreateRelease = %q, %v", u, err)
	}
	u2, err := c.CreateRelease(t.Context(), "acme/app", domain.NewProviderRelease{Tag: "v1.0.0", SHA: sha1, Body: "init"})
	if err != nil || u2 != u {
		t.Fatalf("CreateRelease(idempotent) = %q, %v", u2, err)
	}
	if _, err := c.CreateRelease(t.Context(), "acme/app", domain.NewProviderRelease{Tag: "v1.0.0", SHA: sha2}); !errors.Is(err, domain.ErrTagTaken) {
		t.Fatalf("CreateRelease(conflict) = %v, want ErrTagTaken", err)
	}
}
