package registry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/misarescu/frankie/internal/drivers"
)

// Config is a registry stage's driver configuration (D209).
type Config struct {
	// Credential names an `oci-registry` driver credential (D207): its
	// Endpoint is the registry host and its Username and Secret the login. It
	// is used for any repository on that host; another host is accessed
	// anonymously.
	Credential string `json:"credential"`
	// Source is the image the release's build pushed, e.g.
	// "ghcr.io/org/app", and SourceTag the tag it has there; default
	// "sha-{short}".
	Source    string `json:"source"`
	SourceTag string `json:"sourceTag,omitempty"`
	// Target is the repository the image is published to, and Tags the tags it
	// gets there; default ["{version}"].
	Target string   `json:"target"`
	Tags   []string `json:"tags,omitempty"`
}

var (
	hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	pathRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
	tagRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

const maxTags = 10

// parseConfig reads and checks a stage's config, filling the defaults.
func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%w: registry config: %w", drivers.ErrInvalidConfig, err)
	}
	if c.SourceTag == "" {
		c.SourceTag = "sha-{short}"
	}
	if len(c.Tags) == 0 {
		c.Tags = []string{"{version}"}
	}
	var errs []error
	if strings.TrimSpace(c.Credential) == "" {
		errs = append(errs, errors.New("credential is required"))
	}
	if _, _, err := splitRepo(c.Source); err != nil {
		errs = append(errs, fmt.Errorf("source: %w", err))
	}
	if _, _, err := splitRepo(c.Target); err != nil {
		errs = append(errs, fmt.Errorf("target: %w", err))
	}
	if len(c.Tags) > maxTags {
		errs = append(errs, fmt.Errorf("at most %d tags", maxTags))
	}
	sample := tagValues{Version: "v0.0.0", SHA: strings.Repeat("0", 40)}
	if t, _ := sample.render(c.SourceTag); !tagRE.MatchString(t) {
		errs = append(errs, fmt.Errorf("sourceTag %q is not a tag", c.SourceTag))
	}
	seen := map[string]bool{}
	for _, t := range c.Tags {
		r, _ := sample.render(t)
		switch {
		case !tagRE.MatchString(r):
			errs = append(errs, fmt.Errorf("tag %q is not a tag", t))
		case seen[t]:
			errs = append(errs, fmt.Errorf("tag %q is listed twice", t))
		}
		seen[t] = true
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, fmt.Errorf("%w: registry config: %w", drivers.ErrInvalidConfig, err)
	}
	return c, nil
}

// splitRepo splits "host/path" into its host and repository.
func splitRepo(ref string) (host, repo string, err error) {
	host, repo, ok := strings.Cut(ref, "/")
	if !ok || !hostRE.MatchString(host) || !pathRE.MatchString(repo) {
		return "", "", fmt.Errorf("%q is not a repository like host/name", ref)
	}
	return host, repo, nil
}

// tagValues are what tag templates are filled from.
type tagValues struct {
	Version string // vX.Y.Z of the repository; empty if it has no new version
	SHA     string
}

// render fills a template's {version}, {sha} and {short} (7 characters);
// needsVersion reports whether it uses {version}.
func (v tagValues) render(tmpl string) (tag string, needsVersion bool) {
	short := v.SHA
	if len(short) > 7 {
		short = short[:7]
	}
	return strings.NewReplacer("{version}", v.Version, "{sha}", v.SHA, "{short}", short).Replace(tmpl),
		strings.Contains(tmpl, "{version}")
}

// moving reports whether a template names no placeholder: a tag such as
// "latest" that moves with every release.
func moving(tmpl string) bool { return !strings.Contains(tmpl, "{") }
