package controlplane

import (
	"errors"
	"testing"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

func TestDriverCredentialsLookup(t *testing.T) { // M17, D207
	ctx := t.Context()
	st := storetest.New(t)
	box, err := secrets.NewBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Encrypt([]byte("ghp-token"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateDriverCredential(ctx, store.NewDriverCredential{Name: "ghcr", Kind: "oci-registry", Endpoint: "ghcr.io",
		Username: "bot", SealedSecret: sealed, SecretHint: "••••oken"}); err != nil {
		t.Fatal(err)
	}
	creds := driverCredentials{store: st, box: box}

	got, err := drivers.Lookup(ctx, creds, "ghcr", drivers.CredentialRegistry)
	if err != nil {
		t.Fatal(err)
	}
	want := drivers.Credential{Name: "ghcr", Kind: drivers.CredentialRegistry, Endpoint: "ghcr.io", Username: "bot", Secret: "ghp-token"}
	if got != want {
		t.Fatalf("credential = %+v, want %+v", got, want)
	}

	// A missing name fails for good: invalid config, wrapping ErrNoCredential.
	_, err = drivers.Lookup(ctx, creds, "nope", drivers.CredentialRegistry)
	if !errors.Is(err, drivers.ErrInvalidConfig) || !errors.Is(err, drivers.ErrNoCredential) {
		t.Fatalf("missing err = %v, want ErrInvalidConfig and ErrNoCredential", err)
	}
	// So does one of another kind.
	if _, err = drivers.Lookup(ctx, creds, "ghcr", drivers.CredentialArgoCD); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Fatalf("wrong kind err = %v, want ErrInvalidConfig", err)
	}
	// A secret sealed with another key is an error, not an empty secret.
	other, _ := secrets.NewBox([]byte("ffffffffffffffffffffffffffffffff"))
	if _, err = (driverCredentials{store: st, box: other}).Credential(ctx, "ghcr"); err == nil {
		t.Fatal("a secret sealed with another key was opened")
	}
}
