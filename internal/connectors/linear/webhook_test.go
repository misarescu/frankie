package linear

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/tracker"
)

func sign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return hex.EncodeToString(m.Sum(nil))
}

func TestDecode(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	payload := func(ts time.Time, data string) string {
		return fmt.Sprintf(`{"action":"update","type":"Issue","webhookTimestamp":%d,"data":%s}`, ts.UnixMilli(), data)
	}
	withTeam := `{"identifier":"FL-12","team":{"key":"FL"}}`
	tests := []struct {
		name       string
		body       string
		signature  func(body string) string
		delivery   string
		wantErr    error
		wantScopes []string
	}{
		{"team key", payload(now, withTeam), func(b string) string { return sign("s3cret", b) }, "d1", nil, []string{"FL"}},
		{"identifier prefix when no team", payload(now, `{"identifier":"OPS-3"}`), func(b string) string { return sign("s3cret", b) }, "d1", nil, []string{"OPS"}},
		{"team id only has no scope", payload(now, `{"teamId":"uuid"}`), func(b string) string { return sign("s3cret", b) }, "d1", nil, nil},
		{"recent timestamp either side", payload(now.Add(30*time.Second), withTeam), func(b string) string { return sign("s3cret", b) }, "d1", nil, []string{"FL"}},
		{"wrong secret", payload(now, withTeam), func(b string) string { return sign("other", b) }, "d1", connectors.ErrBadSignature, nil},
		{"unsigned", payload(now, withTeam), func(string) string { return "" }, "d1", connectors.ErrBadSignature, nil},
		{"signature not hex", payload(now, withTeam), func(string) string { return "zz" }, "d1", connectors.ErrBadSignature, nil},
		{"stale", payload(now.Add(-2*time.Minute), withTeam), func(b string) string { return sign("s3cret", b) }, "d1", connectors.ErrBadSignature, nil},
		{"no delivery id", payload(now, withTeam), func(b string) string { return sign("s3cret", b) }, "", connectors.ErrMalformedWebhook, nil},
		{"unreadable body", "not json", func(b string) string { return sign("s3cret", b) }, "d1", connectors.ErrMalformedWebhook, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			h.Set("Linear-Signature", tc.signature(tc.body))
			if tc.delivery != "" {
				h.Set("Linear-Delivery", tc.delivery)
			}
			got, err := decode(now, []byte("s3cret"), h, []byte(tc.body))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || got.ID != tc.delivery || !slices.Equal(got.Scopes, tc.wantScopes) {
				t.Fatalf("decode = %+v, %v; want scopes %v", got, err, tc.wantScopes)
			}
		})
	}
}

func TestDecoderUsesTheClock(t *testing.T) {
	body := fmt.Sprintf(`{"webhookTimestamp":%d,"data":{"team":{"key":"FL"}}}`, time.Now().UnixMilli())
	h := http.Header{}
	h.Set("Linear-Signature", sign("k", body))
	h.Set("Linear-Delivery", "d")
	got, err := Connector{}.Decoder()([]byte("k"), h, []byte(body))
	if err != nil || !slices.Equal(got.Scopes, []string{"FL"}) {
		t.Fatalf("Decoder = %+v, %v", got, err)
	}
}

func hooksHandler(existing []any) (func(gqlCall) gqlReply, *[]gqlCall) {
	var writes []gqlCall
	return func(c gqlCall) gqlReply {
		switch {
		case strings.Contains(c.Query, "teams("):
			return gqlReply{Data: teamReply}
		case strings.Contains(c.Query, "webhooks("):
			return gqlReply{Data: map[string]any{"webhooks": map[string]any{"nodes": existing}}}
		case strings.Contains(c.Query, "webhookUpdate"):
			writes = append(writes, c)
			return gqlReply{Data: map[string]any{"webhookUpdate": map[string]any{"success": true}}}
		default:
			writes = append(writes, c)
			return gqlReply{Data: map[string]any{"webhookCreate": map[string]any{"success": true}}}
		}
	}, &writes
}

func TestRegistrarCreatesTheWebhook(t *testing.T) {
	h, writes := hooksHandler([]any{
		map[string]any{"id": "w-other-team", "url": "https://frankie.example/hooks/abc", "team": map[string]any{"id": "team-2"}},
		map[string]any{"id": "w-other-url", "url": "https://elsewhere.example/hooks", "team": map[string]any{"id": "team-1"}},
		map[string]any{"id": "w-workspace", "url": "https://frankie.example/hooks/abc", "team": nil},
	})
	srv, _ := fakeLinear(t, h)
	exp, err := testConnector(srv).Registrar(tokenConn()).EnsureWebhook(t.Context(), "FL", "https://frankie.example/hooks/abc", "sek")
	if err != nil || !exp.IsZero() {
		t.Fatalf("EnsureWebhook = %v, %v", exp, err)
	}
	if len(*writes) != 1 || !strings.Contains((*writes)[0].Query, "webhookCreate") {
		t.Fatalf("writes = %+v", *writes)
	}
	in, _ := (*writes)[0].Vars["input"].(map[string]any)
	if in["teamId"] != "team-1" || in["url"] != "https://frankie.example/hooks/abc" || in["secret"] != "sek" || in["label"] != "Frankie" {
		t.Errorf("input = %v", in)
	}
	if rt, _ := in["resourceTypes"].([]any); len(rt) != 1 || rt[0] != "Issue" {
		t.Errorf("resourceTypes = %v", in["resourceTypes"])
	}
}

func TestRegistrarUpdatesTheTeamsWebhook(t *testing.T) {
	h, writes := hooksHandler([]any{
		map[string]any{"id": "w1", "url": "https://Frankie.example/hooks/abc/", "team": map[string]any{"id": "team-1"}},
	})
	srv, _ := fakeLinear(t, h)
	if _, err := testConnector(srv).Registrar(tokenConn()).EnsureWebhook(t.Context(), "FL", "https://frankie.example/hooks/abc", "sek"); err != nil {
		t.Fatal(err)
	}
	if len(*writes) != 1 || !strings.Contains((*writes)[0].Query, "webhookUpdate") || (*writes)[0].Vars["id"] != "w1" {
		t.Fatalf("writes = %+v", *writes)
	}
	in, _ := (*writes)[0].Vars["input"].(map[string]any)
	if in["secret"] != "sek" || in["enabled"] != true {
		t.Errorf("input = %v", in)
	}
}

func TestRegistrarErrors(t *testing.T) {
	denied := func(gqlCall) gqlReply {
		return gqlReply{Errors: []map[string]any{{"message": "Forbidden"}}}
	}
	srv, _ := fakeLinear(t, denied)
	conn := tracker.Connection{Auth: "oauth", Token: "t"}
	_, err := testConnector(srv).Registrar(conn).EnsureWebhook(t.Context(), "FL", "https://x/hooks/1", "s")
	if err == nil || !strings.Contains(err.Error(), "Forbidden") || !strings.Contains(err.Error(), "administrator") {
		t.Errorf("oauth err = %v, want the admin hint", err)
	}
	_, err = testConnector(srv).Registrar(tokenConn()).EnsureWebhook(t.Context(), "FL", "https://x/hooks/1", "s")
	if err == nil || strings.Contains(err.Error(), "administrator") {
		t.Errorf("token err = %v", err)
	}
	if _, err := (Connector{}).Registrar(tracker.Connection{}).EnsureWebhook(t.Context(), "FL", "u", "s"); err == nil {
		t.Error("a connection without a token registered")
	}
}
