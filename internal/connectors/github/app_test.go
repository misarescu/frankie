package github

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testRSAKey(t *testing.T, pkcs8 bool) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
		}
		return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func TestGitHubAppJWTAndTokenRefresh(t *testing.T) {
	for _, pkcs8 := range []bool{false, true} {
		name := "pkcs1"
		if pkcs8 {
			name = "pkcs8"
		}
		t.Run(name, func(t *testing.T) {
			key, pemBytes := testRSAKey(t, pkcs8)
			var exchanges atomic.Int32
			curTime := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app/installations/42/access_tokens":
					if r.Method != http.MethodPost {
						http.Error(w, "method", http.StatusMethodNotAllowed)
						return
					}
					auth := r.Header.Get("Authorization")
					jwt, ok := strings.CutPrefix(auth, "Bearer ")
					if !ok {
						http.Error(w, "no bearer", http.StatusUnauthorized)
						return
					}
					parts := strings.Split(jwt, ".")
					if len(parts) != 3 {
						http.Error(w, "bad jwt", http.StatusUnauthorized)
						return
					}
					sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
					sig, err := base64.RawURLEncoding.DecodeString(parts[2])
					if err != nil || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
						http.Error(w, "bad sig", http.StatusUnauthorized)
						return
					}
					var claims map[string]any
					rawClaims, _ := base64.RawURLEncoding.DecodeString(parts[1])
					_ = json.Unmarshal(rawClaims, &claims)
					if claims["iss"] != "99" {
						http.Error(w, "bad iss", http.StatusUnauthorized)
						return
					}
					n := exchanges.Add(1)
					tok := "ghs_tok_1"
					if n > 1 {
						tok = "ghs_tok_2"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"token":      tok,
						"expires_at": curTime.Add(5 * time.Minute).Format(time.RFC3339),
					})
				case "/installation/repositories":
					if r.Header.Get("Authorization") != "Bearer ghs_tok_1" && r.Header.Get("Authorization") != "Bearer ghs_tok_2" {
						http.Error(w, "bad inst token", http.StatusUnauthorized)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"total_count": 1,
						"repositories": []map[string]any{
							{"full_name": "acme/demo", "clone_url": "https://github.com/acme/demo.git", "default_branch": "main", "private": true},
						},
					})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c, err := NewAppClient(99, 42, pemBytes, "https://github.com", srv.URL)
			if err != nil {
				t.Fatalf("NewAppClient: %v", err)
			}
			c.appSource.now = func() time.Time { return curTime }

			summary, err := c.TestConnection(t.Context())
			if err != nil {
				t.Fatalf("TestConnection: %v", err)
			}
			if !strings.Contains(summary, "42") {
				t.Fatalf("unexpected summary %q", summary)
			}
			repos, err := c.ListRepositories(t.Context())
			if err != nil || len(repos) != 1 || repos[0].FullName != "acme/demo" {
				t.Fatalf("ListRepositories = %+v, %v", repos, err)
			}
			// Cached token should be reused without a second exchange.
			if got := exchanges.Load(); got != 1 {
				t.Fatalf("exchanges = %d, want 1", got)
			}

			// Advance past refresh window (within 60s of 5m expiry) -> refreshes.
			curTime = curTime.Add(4*time.Minute + 30*time.Second)
			authFn, err := c.Authorizer(t.Context())
			if err != nil {
				t.Fatalf("Authorizer: %v", err)
			}
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://github.com/acme/demo.git", nil)
			authFn(req)
			user, pass, ok := req.BasicAuth()
			if !ok || user != "x-access-token" || pass != "ghs_tok_2" {
				t.Fatalf("Authorizer basic auth = (%q, %q, %v), want ghs_tok_2", user, pass, ok)
			}
			if got := exchanges.Load(); got != 2 {
				t.Fatalf("exchanges after refresh = %d, want 2", got)
			}
		})
	}
}
