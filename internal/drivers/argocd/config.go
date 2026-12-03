package argocd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// Config is a stage's `config` for the argocd driver (D208).
type Config struct {
	gitops.Target
	// Credential names an `argocd` driver credential (D207): Endpoint is the
	// Argo CD server's URL and Secret an account's API token.
	Credential string `json:"credential"`
	// Application is the Argo CD Application that syncs Path.
	Application string `json:"application"`
}

var (
	credentialRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	applicationRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

// parseConfig reads and checks a stage's config, filling the defaults.
func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("argocd config: %w", err)
	}
	c.Defaults()
	errs := c.Check()
	if !credentialRE.MatchString(c.Credential) {
		errs = append(errs, fmt.Errorf("credential %q is not a credential name", c.Credential))
	}
	if !applicationRE.MatchString(c.Application) {
		errs = append(errs, fmt.Errorf("application %q is not an Argo CD application name", c.Application))
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, fmt.Errorf("argocd config: %w", err)
	}
	return c, nil
}
