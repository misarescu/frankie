package drivers

import (
	"context"
	"errors"
	"testing"
)

// M17 (D207): a stage names a driver credential; a missing one or one of the
// wrong kind fails for good.
func TestLookup(t *testing.T) {
	cs := StaticCredentials{
		"argo": {Name: "argo", Kind: CredentialArgoCD, Endpoint: "http://argocd", Secret: "t"},
		"ghcr": {Name: "ghcr", Kind: CredentialRegistry, Endpoint: "ghcr.io", Username: "u", Secret: "p"},
	}
	broken := errCredentials{errors.New("db down")}
	for _, tc := range []struct {
		name       string
		cs         Credentials
		cred       string
		kind       CredentialKind
		wantErr    bool
		wantConfig bool
	}{
		{name: "found", cs: cs, cred: "argo", kind: CredentialArgoCD},
		{name: "missing", cs: cs, cred: "nope", kind: CredentialArgoCD, wantErr: true, wantConfig: true},
		{name: "wrong kind", cs: cs, cred: "ghcr", kind: CredentialArgoCD, wantErr: true, wantConfig: true},
		{name: "no store", cs: nil, cred: "argo", kind: CredentialArgoCD, wantErr: true, wantConfig: true},
		{name: "store error retries", cs: broken, cred: "argo", kind: CredentialArgoCD, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Lookup(context.Background(), tc.cs, tc.cred, tc.kind)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if errors.Is(err, ErrInvalidConfig) != tc.wantConfig {
				t.Fatalf("err = %v, want ErrInvalidConfig %v", err, tc.wantConfig)
			}
			if err == nil && c.Name != tc.cred {
				t.Fatalf("got %q", c.Name)
			}
		})
	}
}

func TestCredentialKindValid(t *testing.T) {
	for k, want := range map[CredentialKind]bool{CredentialArgoCD: true, CredentialRegistry: true, "helm": false, "": false} {
		if k.Valid() != want {
			t.Errorf("%q.Valid() = %v", k, !want)
		}
	}
}

type errCredentials struct{ err error }

func (e errCredentials) Credential(context.Context, string) (Credential, error) {
	return Credential{}, e.err
}
