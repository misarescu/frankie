package jira

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/tracker"
)

type call struct {
	Method, Path string
	Body         map[string]any
}

// recorder serves h and records every request.
type recorder struct {
	calls []call
	h     func(c call, w http.ResponseWriter)
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	c := call{Method: req.Method, Path: req.URL.Path}
	_ = json.NewDecoder(req.Body).Decode(&c.Body)
	r.calls = append(r.calls, c)
	r.h(c, w)
}

func (r *recorder) paths() string {
	var p []string
	for _, c := range r.calls {
		p = append(p, c.Method+" "+c.Path)
	}
	return strings.Join(p, ", ")
}

func oauthRegistrar(t *testing.T, h http.Handler) tracker.Registrar {
	t.Helper()
	conn := testConn(t, h)
	// OAuth calls go through the gateway under /ex/jira/<cloud id>.
	conn.Auth, conn.CloudID = "oauth", "cid"
	return New(Options{APIBase: conn.BaseURL, Retry: fastRetry}).Registrar(conn)
}

const hookExpiry = "2026-12-30T10:00:00.000+0000"

func TestEnsureWebhookOAuthCreatesAndRefreshes(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) {
		switch c.Method + " " + c.Path {
		case "GET /ex/jira/cid/rest/api/3/webhook":
			_, _ = w.Write([]byte(`{"values":[{"id":1,"jqlFilter":"project = \"OTHER\""}],"isLast":true}`))
		case "POST /ex/jira/cid/rest/api/3/webhook":
			_, _ = w.Write([]byte(`{"webhookRegistrationResult":[{"createdWebhookId":77}]}`))
		case "PUT /ex/jira/cid/rest/api/3/webhook/refresh":
			_, _ = w.Write([]byte(`{"expirationDate":"` + hookExpiry + `"}`))
		default:
			t.Errorf("unexpected %s %s", c.Method, c.Path)
		}
	}}
	exp, err := oauthRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", "ignored")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC); !exp.Equal(want) {
		t.Errorf("expiry = %v", exp)
	}
	create := rec.calls[1].Body
	hooks := create["webhooks"].([]any)[0].(map[string]any)
	if create["url"] != "https://frankie.test/hooks/abc" || hooks["jqlFilter"] != `project = "FS"` || fmt.Sprint(hooks["events"]) != fmt.Sprint(anySlice(dynamicEvents)) {
		t.Errorf("create = %v", create)
	}
	if ids := fmt.Sprint(rec.calls[2].Body["webhookIds"]); ids != "[77]" {
		t.Errorf("refreshed %s", ids)
	}
}

func TestEnsureWebhookOAuthRefreshesExistingWithoutDuplicate(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) {
		switch c.Method {
		case "GET":
			_, _ = w.Write([]byte(`{"values":[{"id":5,"jqlFilter":"project = \"FS\"","url":"https://FRANKIE.test/hooks/abc/"}],"isLast":true}`))
		case "PUT":
			_, _ = w.Write([]byte(`{"expirationDate":"` + hookExpiry + `"}`))
		default:
			t.Errorf("unexpected %s %s", c.Method, c.Path)
		}
	}}
	if _, err := oauthRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", ""); err != nil {
		t.Fatal(err)
	}
	if got := rec.paths(); got != "GET /ex/jira/cid/rest/api/3/webhook, PUT /ex/jira/cid/rest/api/3/webhook/refresh" {
		t.Errorf("calls: %s", got)
	}
}

func TestEnsureWebhookOAuthReplacesWebhookOfOldURL(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) {
		switch c.Method {
		case "GET":
			_, _ = w.Write([]byte(`{"values":[{"id":5,"jqlFilter":"project = \"FS\"","url":"https://old.test/hooks/abc"}],"isLast":true}`))
		case "DELETE":
			w.WriteHeader(202)
		case "POST":
			_, _ = w.Write([]byte(`{"webhookRegistrationResult":[{"createdWebhookId":6}]}`))
		case "PUT":
			_, _ = w.Write([]byte(`{}`))
		}
	}}
	exp, err := oauthRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", "")
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) < 29*24*time.Hour {
		t.Errorf("without a date from Jira the expiry is 30 days out, got %v", exp)
	}
	if fmt.Sprint(rec.calls[1].Body["webhookIds"]) != "[5]" || rec.calls[1].Method != "DELETE" || rec.calls[2].Method != "POST" {
		t.Errorf("calls: %s", rec.paths())
	}
}

func TestEnsureWebhookOAuthRegistrationError(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) {
		if c.Method == "GET" {
			_, _ = w.Write([]byte(`{"values":[],"isLast":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"webhookRegistrationResult":[{"errors":["The URL is not reachable"]}]}`))
	}}
	_, err := oauthRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", "")
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Errorf("err = %v", err)
	}
}

func tokenRegistrar(t *testing.T, h http.Handler) tracker.Registrar {
	t.Helper()
	return New(Options{Retry: fastRetry}).Registrar(testConn(t, h))
}

func TestEnsureWebhookTokenCreates(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) {
		if c.Method == "GET" {
			_, _ = w.Write([]byte(`[{"name":"Frankie OPS","url":"https://frankie.test/hooks/abc","self":"https://x/rest/webhooks/1.0/webhook/3"}]`))
			return
		}
		w.WriteHeader(201)
	}}
	exp, err := tokenRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", "s3cret")
	if err != nil || !exp.IsZero() {
		t.Fatalf("expiry %v, err %v", exp, err)
	}
	if rec.paths() != "GET /rest/webhooks/1.0/webhook, POST /rest/webhooks/1.0/webhook" {
		t.Fatalf("calls: %s", rec.paths())
	}
	b := rec.calls[1].Body
	filters := b["filters"].(map[string]any)
	if b["name"] != "Frankie FS" || b["url"] != "https://frankie.test/hooks/abc" || b["secret"] != "s3cret" || filters["issue-related-events-section"] != `project = "FS"` {
		t.Errorf("body = %v", b)
	}
}

func TestEnsureWebhookTokenUpdatesByName(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) {
		if c.Method == "GET" {
			_, _ = w.Write([]byte(`[{"name":"Frankie FS","url":"https://old.test/x","self":"https://x/rest/webhooks/1.0/webhook/3"}]`))
			return
		}
		w.WriteHeader(200)
	}}
	if _, err := tokenRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if rec.paths() != "GET /rest/webhooks/1.0/webhook, PUT /rest/webhooks/1.0/webhook/3" || rec.calls[1].Body["url"] != "https://frankie.test/hooks/abc" {
		t.Errorf("calls: %s %v", rec.paths(), rec.calls[1].Body)
	}
}

func TestEnsureWebhookTokenNeedsAdministrator(t *testing.T) {
	rec := &recorder{h: func(c call, w http.ResponseWriter) { w.WriteHeader(403) }}
	_, err := tokenRegistrar(t, rec).EnsureWebhook(t.Context(), "FS", "https://frankie.test/hooks/abc", "s")
	if !errors.Is(err, ErrNotAdmin) || !strings.Contains(err.Error(), "administrator global permission") {
		t.Errorf("err = %v", err)
	}
}
