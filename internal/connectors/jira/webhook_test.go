package jira

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
)

var hookSecret = []byte("s3cret")

func hmacHex(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func jwt(secret []byte, header, claims string) string {
	signing := b64(header) + "." + b64(claims)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(signing))
	return signing + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

const issueEvent = `{"webhookEvent":"jira:issue_updated","issue":{"id":"10042","key":"FS-12","fields":{"project":{"key":"FS"}}}}`

func TestDecodeWebhookHMAC(t *testing.T) {
	body := []byte(issueEvent)
	good := http.Header{"X-Hub-Signature": {"sha256=" + hmacHex(hookSecret, body)}, "X-Atlassian-Webhook-Identifier": {"d-1"}}
	d, err := decodeWebhook(hookSecret, good, body)
	if err != nil || d.ID != "d-1" || fmt.Sprint(d.Scopes) != "[FS]" {
		t.Fatalf("got %+v, %v", d, err)
	}
	tests := []struct {
		name   string
		secret []byte
		header http.Header
		body   []byte
		want   error
	}{
		{"wrong secret", []byte("other"), good, body, connectors.ErrBadSignature},
		{"empty secret", nil, good, body, connectors.ErrBadSignature},
		{"body changed", hookSecret, good, []byte(issueEvent + " "), connectors.ErrBadSignature},
		{"not hex", hookSecret, http.Header{"X-Hub-Signature": {"sha256=zz"}}, body, connectors.ErrBadSignature},
		{"wrong scheme", hookSecret, http.Header{"X-Hub-Signature": {"sha1=" + hmacHex(hookSecret, body)}}, body, connectors.ErrBadSignature},
		{"unsigned", hookSecret, http.Header{"X-Atlassian-Webhook-Identifier": {"d"}}, body, connectors.ErrBadSignature},
		{"no delivery id", hookSecret, http.Header{"X-Hub-Signature": good["X-Hub-Signature"]}, body, connectors.ErrMalformedWebhook},
		{"not JSON", hookSecret, http.Header{"X-Hub-Signature": {"sha256=" + hmacHex(hookSecret, []byte("nope"))}, "X-Atlassian-Webhook-Identifier": {"d"}}, []byte("nope"), connectors.ErrMalformedWebhook},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decodeWebhook(tt.secret, tt.header, tt.body); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestDecodeWebhookJWT(t *testing.T) {
	hdr := `{"alg":"HS256","typ":"JWT"}`
	future := fmt.Sprintf(`{"iss":"x","exp":%d}`, time.Now().Add(time.Hour).Unix())
	past := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(-time.Hour).Unix())
	notYet := fmt.Sprintf(`{"exp":%d,"nbf":%d}`, time.Now().Add(2*time.Hour).Unix(), time.Now().Add(time.Hour).Unix())
	body := []byte(issueEvent)
	with := func(token string) http.Header {
		return http.Header{"Authorization": {"Bearer " + token}, "X-Atlassian-Webhook-Identifier": {"d-2"}}
	}
	tests := []struct {
		name   string
		header http.Header
		want   error
	}{
		{"valid", with(jwt(hookSecret, hdr, future)), nil},
		{"lowercase scheme", http.Header{"Authorization": {"bearer " + jwt(hookSecret, hdr, future)}, "X-Atlassian-Webhook-Identifier": {"d"}}, nil},
		{"wrong secret", with(jwt([]byte("x"), hdr, future)), connectors.ErrBadSignature},
		{"expired", with(jwt(hookSecret, hdr, past)), connectors.ErrBadSignature},
		{"not yet valid", with(jwt(hookSecret, hdr, notYet)), connectors.ErrBadSignature},
		{"no exp", with(jwt(hookSecret, hdr, `{"iss":"x"}`)), connectors.ErrBadSignature},
		{"alg none", with(b64(`{"alg":"none"}`) + "." + b64(future) + "."), connectors.ErrBadSignature},
		{"other alg", with(jwt(hookSecret, `{"alg":"HS512"}`, future)), connectors.ErrBadSignature},
		{"two parts", with("a.b"), connectors.ErrBadSignature},
		{"garbage", with("a.b.c"), connectors.ErrBadSignature},
		{"basic auth is not a signature", http.Header{"Authorization": {"Basic abc"}, "X-Atlassian-Webhook-Identifier": {"d"}}, connectors.ErrBadSignature},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := decodeWebhook(hookSecret, tt.header, body)
			if !errors.Is(err, tt.want) || (tt.want == nil && fmt.Sprint(d.Scopes) != "[FS]") {
				t.Errorf("got %+v, %v; want %v", d, err, tt.want)
			}
		})
	}
}

func TestDecodeWebhookScopes(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"project key", issueEvent, "[FS]"},
		{"key prefix when the payload has no project", `{"issue":{"key":"OPS-3"}}`, "[OPS]"},
		{"nothing Frankie reads", `{"webhookEvent":"project_created"}`, "[]"},
		{"link event", `{"webhookEvent":"issuelink_created","issueLink":{"id":1}}`, "[]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			h := http.Header{"X-Hub-Signature": {"sha256=" + hmacHex(hookSecret, body)}, "X-Atlassian-Webhook-Identifier": {"d"}}
			d, err := decodeWebhook(hookSecret, h, body)
			if err != nil || fmt.Sprint(d.Scopes) != tt.want {
				t.Errorf("got %+v, %v", d, err)
			}
		})
	}
}

func TestConnectorDecoderIsTheDecoder(t *testing.T) {
	body := []byte(issueEvent)
	h := http.Header{"X-Hub-Signature": {"sha256=" + hmacHex(hookSecret, body)}, "X-Atlassian-Webhook-Identifier": {"d"}}
	if _, err := New(Options{}).Decoder()(hookSecret, h, body); err != nil {
		t.Error(err)
	}
}
