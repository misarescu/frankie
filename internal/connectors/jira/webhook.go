package jira

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/tracker"
)

// Decoder verifies Jira Cloud's two kinds of delivery with the one secret the
// receiver holds for the connection (D236):
//
//   - An admin (system) webhook registered with a secret, used by token
//     connections, is signed with `X-Hub-Signature: sha256=<hex HMAC-SHA256
//     of the raw body>`, keyed with that secret.
//   - A dynamic webhook of an OAuth 2.0 app carries `Authorization: Bearer
//     <JWT>`, an HS256 JWT signed with the app's client secret, so the receiver
//     passes the OAuth app's client secret for such connections. Its exp (and
//     nbf) claims are checked.
//
// Both carry `X-Atlassian-Webhook-Identifier`, the delivery ID. A delivery's
// scope is its issue's project key.
func (*Connector) Decoder() tracker.Decoder { return decodeWebhook }

func decodeWebhook(secret []byte, h http.Header, body []byte) (tracker.Delivery, error) {
	if len(secret) == 0 {
		return tracker.Delivery{}, connectors.ErrBadSignature
	}
	switch sig, bearer := h.Get("X-Hub-Signature"), bearerToken(h.Get("Authorization")); {
	case sig != "":
		if !validHMAC(secret, sig, body) {
			return tracker.Delivery{}, connectors.ErrBadSignature
		}
	case bearer != "":
		if !validJWT(secret, bearer, time.Now()) {
			return tracker.Delivery{}, connectors.ErrBadSignature
		}
	default:
		return tracker.Delivery{}, connectors.ErrBadSignature
	}
	id := h.Get("X-Atlassian-Webhook-Identifier")
	if id == "" {
		return tracker.Delivery{}, fmt.Errorf("%w: no X-Atlassian-Webhook-Identifier", connectors.ErrMalformedWebhook)
	}
	var p struct {
		Issue *struct {
			Key    string `json:"key"`
			Fields struct {
				Project struct {
					Key string `json:"key"`
				} `json:"project"`
			} `json:"fields"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return tracker.Delivery{}, fmt.Errorf("%w: %w", connectors.ErrMalformedWebhook, err)
	}
	d := tracker.Delivery{ID: id}
	if p.Issue != nil {
		key := p.Issue.Fields.Project.Key
		if key == "" {
			if i := strings.LastIndexByte(p.Issue.Key, '-'); i > 0 {
				key = p.Issue.Key[:i]
			}
		}
		if key != "" {
			d.Scopes = []string{key}
		}
	}
	return d, nil
}

func bearerToken(v string) string {
	if len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
		return strings.TrimSpace(v[7:])
	}
	return ""
}

func validHMAC(secret []byte, header string, body []byte) bool {
	hexSum, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return false
	}
	got, err := hex.DecodeString(hexSum)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// validJWT checks an HS256 JWT's signature and its time claims; no other
// algorithm is accepted.
func validJWT(secret []byte, token string, now time.Time) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hdrRaw, &hdr) != nil || hdr.Alg != "HS256" {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return false
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Exp *float64 `json:"exp"`
		Nbf *float64 `json:"nbf"`
	}
	if json.Unmarshal(claimsRaw, &claims) != nil {
		return false
	}
	const leeway = 60 * time.Second
	if claims.Exp == nil || now.After(time.Unix(int64(*claims.Exp), 0).Add(leeway)) {
		return false
	}
	if claims.Nbf != nil && now.Add(leeway).Before(time.Unix(int64(*claims.Nbf), 0)) {
		return false
	}
	return true
}
