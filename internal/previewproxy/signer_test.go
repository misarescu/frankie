package previewproxy

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func testSigner(t *testing.T, now *time.Time) *Signer {
	t.Helper()
	s, err := NewSigner(DeriveKey([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	return s
}

func TestSignerTicket_M20_1(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := testSigner(t, &now)
	tk, err := s.IssueTicket("gc-1.example.org", "user-1", "state-state-state-1", testSession)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.VerifyTicket(tk, "gc-1.example.org")
	if err != nil || c.User != "user-1" || c.State != StateHash("state-state-state-1") || c.Nonce == "" {
		t.Fatalf("verify = %+v, %v", c, err)
	}
	if got := time.Unix(c.Exp, 0).Sub(now); got != TicketTTL {
		t.Errorf("ticket lives %v, want %v", got, TicketTTL)
	}

	cases := []struct {
		name  string
		token string
		host  string
		at    time.Duration
		want  error
	}{
		{"another host", tk, "gc-2.example.org", 0, ErrInvalidToken},
		{"expired", tk, "gc-1.example.org", TicketTTL, ErrExpiredToken},
		{"garbage", "pvt1.x.y", "gc-1.example.org", 0, ErrInvalidToken},
		{"empty", "", "gc-1.example.org", 0, ErrInvalidToken},
		{"tampered", tk[:len(tk)-2] + "AA", "gc-1.example.org", 0, ErrInvalidToken},
		{"a cookie is not a ticket", mustCookie(t, s, "gc-1.example.org"), "gc-1.example.org", 0, ErrInvalidToken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			later := now.Add(tc.at)
			s2 := &Signer{key: s.key, now: func() time.Time { return later }}
			if _, err := s2.VerifyTicket(tc.token, tc.host); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}

	other, _ := NewSigner(DeriveKey([]byte("another-key-another-key-another-key")))
	other.now = s.now
	if _, err := other.VerifyTicket(tk, "gc-1.example.org"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("a ticket signed with another key verified: %v", err)
	}
}

func mustCookie(t *testing.T, s *Signer, host string) string {
	t.Helper()
	c, err := s.IssueCookie(host, "user-1", testSession)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSignerCookie_M20_1(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := testSigner(t, &now)
	ck := mustCookie(t, s, "gc-1.example.org")
	c, err := s.VerifyCookie(ck, "gc-1.example.org")
	if err != nil || c.User != "user-1" {
		t.Fatalf("verify = %+v, %v", c, err)
	}
	if got := time.Unix(c.Exp, 0).Sub(now); got != CookieTTL {
		t.Errorf("cookie lives %v, want %v", got, CookieTTL)
	}
	if _, err := s.VerifyCookie(ck, "gc-2.example.org"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("cookie accepted on another host: %v", err)
	}
	tk, _ := s.IssueTicket("gc-1.example.org", "user-1", "state-state-state-1", testSession)
	if _, err := s.VerifyCookie(tk, "gc-1.example.org"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("ticket accepted as a cookie: %v", err)
	}
	later := &Signer{key: s.key, now: func() time.Time { return now.Add(CookieTTL) }}
	if _, err := later.VerifyCookie(ck, "gc-1.example.org"); !errors.Is(err, ErrExpiredToken) {
		t.Errorf("expired cookie: %v", err)
	}
}

func TestSignerRefusesEmptyAndShortKeys_M20_1(t *testing.T) {
	if _, err := NewSigner([]byte("short")); err == nil {
		t.Error("a short key was accepted")
	}
	now := time.Now()
	s := testSigner(t, &now)
	if _, err := s.IssueTicket("", "u", "state-state-state-1", testSession); err == nil {
		t.Error("ticket without a host")
	}
	if _, err := s.IssueTicket("h", "u", "", testSession); err == nil {
		t.Error("ticket without a state")
	}
	if _, err := s.IssueCookie("h", "", testSession); err == nil {
		t.Error("cookie without a user")
	}
}

func TestDeriveKey_M20_1(t *testing.T) {
	a, b := DeriveKey([]byte("k1-k1-k1-k1-k1-k1-k1-k1-k1-k1-k1")), DeriveKey([]byte("k2-k2-k2-k2-k2-k2-k2-k2-k2-k2-k2"))
	if len(a) != 32 || string(a) == string(b) {
		t.Errorf("derived keys: %d bytes, distinct = %v", len(a), string(a) != string(b))
	}
	if strings.Contains(string(a), "k1-k1") {
		t.Error("the derived key shows its input")
	}
}

// M20.1 (D263): a ticket or a cookie without a session is no token.
func TestSignerBindsTheSession_M20_1(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := testSigner(t, &now)
	if _, err := s.IssueTicket("h", "u", "state-state-state-1", nil); err == nil {
		t.Error("ticket without a session")
	}
	if _, err := s.IssueCookie("h", "u", nil); err == nil {
		t.Error("cookie without a session")
	}
	ck := mustCookie(t, s, "gc-1.example.org")
	c, err := s.VerifyCookie(ck, "gc-1.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.SessionHash(); err != nil || string(got) != string(testSession) {
		t.Errorf("session = %q, %v", got, err)
	}
	// A cookie signed with no session claim does not verify.
	bare, err := s.issue(cookiePrefix, Claims{Host: "gc-1.example.org", User: "user-1"}, CookieTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyCookie(bare, "gc-1.example.org"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("cookie with no session: %v", err)
	}
	bareTicket, _ := s.issue(ticketPrefix, Claims{Host: "gc-1.example.org", User: "u", State: "x", Nonce: "n"}, TicketTTL)
	if _, err := s.VerifyTicket(bareTicket, "gc-1.example.org"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("ticket with no session: %v", err)
	}
}
