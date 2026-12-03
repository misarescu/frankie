package drivers

import (
	"context"
	"errors"
	"fmt"
)

// CredentialKind is what a driver credential is for (D207).
type CredentialKind string

// Credential kinds.
const (
	// CredentialArgoCD is an Argo CD API server and an account's API token
	// (the argocd driver, D208).
	CredentialArgoCD CredentialKind = "argocd"
	// CredentialRegistry is an OCI registry host and a username and token that
	// may push to it (the registry driver, D209).
	CredentialRegistry CredentialKind = "oci-registry"
)

// Valid reports whether k is a known kind.
func (k CredentialKind) Valid() bool { return k == CredentialArgoCD || k == CredentialRegistry }

// Credential is a credential a person entered in Settings for drivers that
// reach a system other than the git provider (D207). A stage's config names
// it; only control-plane Activities ever see Secret.
type Credential struct {
	Name string
	Kind CredentialKind
	// Endpoint is the Argo CD server's URL (e.g. http://argocd.stages.svc)
	// or the registry's host (e.g. ghcr.io).
	Endpoint string
	// Username is the registry user; empty for Argo CD.
	Username string
	// Secret is the token, decrypted.
	Secret string
}

// ErrNoCredential: no credential has the name a stage gives.
var ErrNoCredential = errors.New("no such driver credential")

// Credentials looks driver credentials up by name.
type Credentials interface {
	Credential(ctx context.Context, name string) (Credential, error)
}

// Lookup returns the credential named name, which must be of kind; a missing
// one or one of another kind wraps ErrInvalidConfig, so a stage naming it fails
// for good rather than retrying.
func Lookup(ctx context.Context, cs Credentials, name string, kind CredentialKind) (Credential, error) {
	if cs == nil {
		return Credential{}, fmt.Errorf("%w: credential %q: %w", ErrInvalidConfig, name, ErrNoCredential)
	}
	c, err := cs.Credential(ctx, name)
	if errors.Is(err, ErrNoCredential) {
		return Credential{}, fmt.Errorf("%w: credential %q: %w", ErrInvalidConfig, name, err)
	}
	if err != nil {
		return Credential{}, fmt.Errorf("credential %q: %w", name, err)
	}
	if c.Kind != kind {
		return Credential{}, fmt.Errorf("%w: credential %q is %s, not %s", ErrInvalidConfig, name, c.Kind, kind)
	}
	return c, nil
}

// StaticCredentials is a fixed set of credentials by name, for tests and for a
// deployment that has no store.
type StaticCredentials map[string]Credential

// Credential implements Credentials.
func (s StaticCredentials) Credential(_ context.Context, name string) (Credential, error) {
	c, ok := s[name]
	if !ok {
		return Credential{}, fmt.Errorf("%q: %w", name, ErrNoCredential)
	}
	return c, nil
}
