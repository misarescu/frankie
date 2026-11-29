package secrets

import (
	"bytes"
	"testing"
)

func TestBoxRoundTrip(t *testing.T) {
	if _, err := NewBox([]byte("too-short")); err == nil {
		t.Fatal("short key accepted")
	}
	box, err := NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("ghp_super_secret_token_1234")
	ct1, err := box.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	ct2, err := box.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ct1, ct2) {
		t.Error("two encryptions of the same plaintext produced identical ciphertext")
	}
	if bytes.Contains(ct1, plain) {
		t.Error("ciphertext contains plaintext")
	}
	got, err := box.Decrypt(ct1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("decrypted = %q, want %q", got, plain)
	}

	// Wrong key fails.
	other, _ := NewBox([]byte("fedcba9876543210fedcba9876543210"))
	if _, err := other.Decrypt(ct1); err == nil {
		t.Error("decryption with wrong key succeeded")
	}

	// Tampering fails.
	tampered := bytes.Clone(ct1)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := box.Decrypt(tampered); err == nil {
		t.Error("decryption of tampered ciphertext succeeded")
	}

	// Empty plaintext round-trips (used for public seeded connections without a token).
	emptyCT, err := box.Encrypt(nil)
	if err != nil {
		t.Fatal(err)
	}
	emptyPT, err := box.Decrypt(emptyCT)
	if err != nil || len(emptyPT) != 0 {
		t.Errorf("empty decrypt = %q, %v", emptyPT, err)
	}
}

func TestHint(t *testing.T) {
	appID, instID := int64(42), int64(99)
	if got := Hint("github_app", "pem", &appID, &instID); got != "App #42 / installation #99" {
		t.Errorf("github_app hint = %q", got)
	}
	if got := Hint("token", "", nil, nil); got != "none (public)" {
		t.Errorf("empty token hint = %q", got)
	}
	if got := Hint("token", "glpat-abcdef1234", nil, nil); got != "••••1234" {
		t.Errorf("token hint = %q", got)
	}
}
