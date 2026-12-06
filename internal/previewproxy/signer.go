package previewproxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ticketPrefix = "pvt1"
	cookiePrefix = "pvc1"

	// TicketTTL is how long a handshake ticket may be redeemed (M20.1, D263).
	TicketTTL = 60 * time.Second
	// CookieTTL is how long a preview cookie admits a browser before the
	// handshake runs again.
	CookieTTL = 12 * time.Hour

	// keyLabel separates the preview signing key from every other use of the
	// credentials key.
	keyLabel = "frankie/previews/v1"
)

var (
	// ErrInvalidToken means the token is malformed, signed with another key,
	// of the other kind, or made for another host.
	ErrInvalidToken = errors.New("previewproxy: invalid token")
	// ErrExpiredToken means the token was valid but has expired.
	ErrExpiredToken = errors.New("previewproxy: token expired")
)

// Claims is what a ticket or a preview cookie says: one person may open one
// preview host until Exp. Neither carries a permission: access is read from
// Postgres on every use (D187), so a removed role applies at once.
type Claims struct {
	Host string `json:"h"`
	User string `json:"u"`
	// State binds a ticket to the browser that asked for it: the SHA-256 of
	// the value of its state cookie (StateHash), so a ticket minted for someone
	// else cannot sign this browser in and a leaked ticket does not carry the
	// secret that redeems it. Empty on cookies.
	State string `json:"s,omitempty"`
	// Session is the hash of the Frankie session the person signed in with
	// (base64url), carried from the ticket to the cookie: the cookie admits
	// only while that session exists, so signing out or revoking it ends
	// access to every preview (M20.1, D263). The hash is a lookup key, not a
	// credential: the session cookie is its preimage.
	Session string `json:"x,omitempty"`
	// Nonce makes a ticket single-use.
	Nonce string `json:"n,omitempty"`
	Exp   int64  `json:"e"` // Unix seconds
}

// Signer issues and verifies tickets and cookies with HMAC-SHA256, after
// internal/egress's signer. Tickets and cookies carry different prefixes, so
// one cannot stand in for the other.
type Signer struct {
	key []byte
	now func() time.Time
}

// DeriveKey derives the preview signing key from the credentials key
// (FRANKIE_CREDENTIALS_KEY) under a fixed label: the same secret is never used
// for two purposes.
func DeriveKey(credentialsKey []byte) []byte {
	m := hmac.New(sha256.New, credentialsKey)
	m.Write([]byte(keyLabel))
	return m.Sum(nil)
}

// NewSigner returns a signer for key, which must be at least 32 bytes (use
// DeriveKey).
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < 32 {
		return nil, errors.New("previewproxy: signing key must be at least 32 bytes")
	}
	return &Signer{key: key, now: time.Now}, nil
}

// StateHash is what a ticket carries of a handshake's state: the SHA-256 of the
// state cookie's value, base64url.
func StateHash(state string) string {
	sum := sha256.Sum256([]byte(state))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// IssueTicket signs a ticket for user to open host, valid for TicketTTL, bound
// to state (the value of the browser's state cookie, kept as its hash) and to
// session, the hash of the Frankie session that asked.
func (s *Signer) IssueTicket(host, user, state string, session []byte) (string, error) {
	if host == "" || user == "" || state == "" || len(session) == 0 {
		return "", errors.New("previewproxy: ticket needs a host, a user, a state and a session")
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("previewproxy: nonce: %w", err)
	}
	return s.issue(ticketPrefix, Claims{Host: host, User: user, State: StateHash(state), Session: base64.RawURLEncoding.EncodeToString(session), Nonce: base64.RawURLEncoding.EncodeToString(nonce)}, TicketTTL)
}

// IssueCookie signs the value of a preview cookie for user on host, valid for
// CookieTTL and only while the Frankie session with the hash session lasts.
func (s *Signer) IssueCookie(host, user string, session []byte) (string, error) {
	if host == "" || user == "" || len(session) == 0 {
		return "", errors.New("previewproxy: cookie needs a host, a user and a session")
	}
	return s.issue(cookiePrefix, Claims{Host: host, User: user, Session: base64.RawURLEncoding.EncodeToString(session)}, CookieTTL)
}

// SessionHash returns the hash of the Frankie session the claims are bound to.
func (c Claims) SessionHash() ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(c.Session)
	if err != nil || len(b) == 0 {
		return nil, ErrInvalidToken
	}
	return b, nil
}

// VerifyTicket checks a ticket's signature, expiry and host.
func (s *Signer) VerifyTicket(token, host string) (Claims, error) {
	c, err := s.verify(ticketPrefix, token, host)
	if err != nil {
		return Claims{}, err
	}
	if c.State == "" || c.Nonce == "" {
		return Claims{}, ErrInvalidToken
	}
	if _, err := c.SessionHash(); err != nil {
		return Claims{}, err
	}
	return c, nil
}

// VerifyCookie checks a preview cookie's signature, expiry and host.
func (s *Signer) VerifyCookie(token, host string) (Claims, error) {
	c, err := s.verify(cookiePrefix, token, host)
	if err != nil {
		return Claims{}, err
	}
	if _, err := c.SessionHash(); err != nil {
		return Claims{}, err
	}
	return c, nil
}

func (s *Signer) issue(prefix string, c Claims, ttl time.Duration) (string, error) {
	c.Exp = s.now().Add(ttl).Unix()
	payload, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("previewproxy: encode claims: %w", err)
	}
	body := prefix + "." + base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + base64.RawURLEncoding.EncodeToString(s.mac(body)), nil
}

func (s *Signer) verify(prefix, token, host string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != prefix {
		return Claims{}, ErrInvalidToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, s.mac(parts[0]+"."+parts[1])) {
		return Claims{}, ErrInvalidToken
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	var c Claims
	if err := json.Unmarshal(payload, &c); err != nil || c.Host == "" || c.User == "" || c.Exp == 0 {
		return Claims{}, ErrInvalidToken
	}
	if c.Host != host {
		return Claims{}, ErrInvalidToken
	}
	if !s.now().Before(time.Unix(c.Exp, 0)) {
		return Claims{}, ErrExpiredToken
	}
	return c, nil
}

func (s *Signer) mac(body string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(body))
	return m.Sum(nil)
}
