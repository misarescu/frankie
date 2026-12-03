package controlplane

import (
	"context"
	"errors"
	"fmt"

	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

// driverCredentials gives release drivers the credentials an administrator
// entered in Settings (D207): it reads them from Postgres on each lookup and
// opens the secret with the credentials key, so an edit applies to the next
// stage with no restart.
type driverCredentials struct {
	store *store.Store
	box   *secrets.Box
}

// Credential implements drivers.Credentials. A name no row has wraps
// drivers.ErrNoCredential.
func (d driverCredentials) Credential(ctx context.Context, name string) (drivers.Credential, error) {
	row, err := d.store.GetDriverCredentialByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return drivers.Credential{}, fmt.Errorf("%q: %w", name, drivers.ErrNoCredential)
	}
	if err != nil {
		return drivers.Credential{}, fmt.Errorf("read driver credential %q: %w", name, err)
	}
	if d.box == nil {
		return drivers.Credential{}, fmt.Errorf("driver credential %q: credentials encryption key is not configured", name)
	}
	secret, err := d.box.Decrypt(row.SealedSecret)
	if err != nil {
		return drivers.Credential{}, fmt.Errorf("open driver credential %q: %w", name, err)
	}
	return drivers.Credential{Name: row.Name, Kind: drivers.CredentialKind(row.Kind), Endpoint: row.Endpoint,
		Username: row.Username, Secret: string(secret)}, nil
}
