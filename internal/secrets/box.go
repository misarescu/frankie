// Package secrets encrypts git connection credentials at rest in Postgres
// using AES-256-GCM with a deployment-provided key (M11, open question 23).
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

// MinKeyLen is the minimum length of the deployment encryption secret.
const MinKeyLen = 32

const formatVersion byte = 1

// Box encrypts and decrypts credentials with AES-256-GCM.
type Box struct {
	aead cipher.AEAD
}

// NewBox constructs a Box from a deployment secret of at least MinKeyLen bytes.
// The secret is hashed with SHA-256 to obtain a uniform 32-byte AES-256 key.
func NewBox(key []byte) (*Box, error) {
	if len(key) < MinKeyLen {
		return nil, fmt.Errorf("secrets: encryption key must be at least %d bytes", MinKeyLen)
	}
	sum := sha256.Sum256(key)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, fmt.Errorf("secrets: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secrets: gcm: %w", err)
	}
	return &Box{aead: aead}, nil
}

// Encrypt seals plaintext into a versioned nonce+ciphertext blob.
func (b *Box) Encrypt(plaintext []byte) ([]byte, error) {
	if b == nil || b.aead == nil {
		return nil, errors.New("secrets: encryption key not configured")
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("secrets: nonce: %w", err)
	}
	out := make([]byte, 1, 1+len(nonce)+len(plaintext)+b.aead.Overhead())
	out[0] = formatVersion
	out = append(out, nonce...)
	return b.aead.Seal(out, nonce, plaintext, []byte{formatVersion}), nil
}

// Decrypt opens a blob produced by Encrypt.
func (b *Box) Decrypt(blob []byte) ([]byte, error) {
	if b == nil || b.aead == nil {
		return nil, errors.New("secrets: encryption key not configured")
	}
	ns := b.aead.NonceSize()
	if len(blob) < 1+ns+b.aead.Overhead() {
		return nil, errors.New("secrets: malformed ciphertext")
	}
	if blob[0] != formatVersion {
		return nil, fmt.Errorf("secrets: unsupported ciphertext version %d", blob[0])
	}
	nonce, ct := blob[1:1+ns], blob[1+ns:]
	pt, err := b.aead.Open(nil, nonce, ct, []byte{formatVersion})
	if err != nil {
		return nil, fmt.Errorf("secrets: decrypt: %w", err)
	}
	return pt, nil
}

// Hint returns a non-secret display hint for a stored credential.
func Hint(authType, secret string, appID, installationID *int64) string {
	if authType == "github_app" && appID != nil && installationID != nil {
		return fmt.Sprintf("App #%d / installation #%d", *appID, *installationID)
	}
	if secret == "" {
		return "none (public)"
	}
	if len(secret) <= 4 {
		return "****"
	}
	return "••••" + secret[len(secret)-4:]
}
