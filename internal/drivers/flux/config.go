package flux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/misarescu/frankie/internal/drivers/gitops"
)

// Config is a stage's `config` for the flux driver (D117).
type Config struct {
	gitops.Target
	// VersionURL reports the version the stage runs, as JSON; the stage runs
	// a release once VersionField matches its commit.
	VersionURL string `json:"versionURL"`
	// VersionField is the JSON field holding the version; default "version".
	VersionField string `json:"versionField,omitempty"`
}

var fieldRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseConfig reads and checks a stage's config, filling the defaults.
func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("flux config: %w", err)
	}
	c.Defaults()
	if c.VersionField == "" {
		c.VersionField = "version"
	}
	errs := append(c.Check(), checkVersionField(c.VersionField)...)
	if err := gitops.CheckURL("versionURL", c.VersionURL); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, fmt.Errorf("flux config: %w", err)
	}
	return c, nil
}

// checkShared checks the fields the flux and flux-preview drivers share: the
// GitOps repository, its branch, the file the driver writes, the image tag
// template and the version field.
func checkShared(repo, branch, file, tag, versionField string) []error {
	return append(gitops.CheckShared(repo, branch, file, tag), checkVersionField(versionField)...)
}

func checkVersionField(f string) []error {
	if !fieldRE.MatchString(f) {
		return []error{fmt.Errorf("versionField %q is not a field name", f)}
	}
	return nil
}

func renderTag(tmpl, sha string) string { return gitops.RenderTag(tmpl, sha) }

func short(sha string) string { return gitops.Short(sha) }
