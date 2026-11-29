package flagd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/misarescu/frankie/internal/drivers"
)

// Config is a stage's `config` for the flagd driver (D160).
type Config struct {
	// Repo is the GitOps repository, "owner/name".
	Repo string `json:"repo"`
	// Branch is the branch Flux syncs; default main.
	Branch string `json:"branch,omitempty"`
	// Path is the flagd flag definition file (JSON) the app's flagd reads.
	Path string `json:"path"`
	// EvaluateURL is the OFREP base of the flagd that serves Path, e.g.
	// http://flagd.staging.svc:8016/ofrep/v1; Status asks it which
	// revision of a flag it serves.
	EvaluateURL string `json:"evaluateURL"`
	// Rules say who each audience is, as JSONLogic conditions over the
	// evaluation context.
	Rules Rules `json:"rules,omitempty"`
}

// Rules are the audiences a rollout step opens a flag to. A rule is a
// JSONLogic condition: a JSON object.
type Rules struct {
	// Internal selects the project's own people.
	Internal json.RawMessage `json:"internal,omitempty"`
	// TestPool selects the volunteers who test before everyone.
	TestPool json.RawMessage `json:"test-pool,omitempty"`
}

var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// parseConfig reads and checks a stage's config, filling the defaults.
func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("flagd config: %w", err)
	}
	if c.Branch == "" {
		c.Branch = "main"
	}
	var errs []error
	if !repoRE.MatchString(c.Repo) {
		errs = append(errs, fmt.Errorf("repo %q is not owner/name", c.Repo))
	}
	if strings.ContainsAny(c.Branch, " ~^:?*[\\") || strings.HasPrefix(c.Branch, "-") || strings.Contains(c.Branch, "..") {
		errs = append(errs, fmt.Errorf("branch %q is not a branch name", c.Branch))
	}
	if c.Path == "" || path.IsAbs(c.Path) || path.Clean(c.Path) != c.Path || strings.HasPrefix(c.Path, "../") || !strings.HasSuffix(c.Path, ".json") {
		errs = append(errs, fmt.Errorf("path %q must be a clean relative path to a .json file", c.Path))
	}
	if u, err := url.Parse(c.EvaluateURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		errs = append(errs, fmt.Errorf("evaluateURL %q must be an http(s) URL without credentials, query or fragment", c.EvaluateURL))
	}
	if c.Rules.Internal != nil && drivers.ValidateObject(c.Rules.Internal) != nil {
		errs = append(errs, errors.New("rules.internal must be a JSON object (a JSONLogic condition)"))
	}
	if c.Rules.TestPool != nil && drivers.ValidateObject(c.Rules.TestPool) != nil {
		errs = append(errs, errors.New("rules.test-pool must be a JSON object (a JSONLogic condition)"))
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, fmt.Errorf("flagd config: %w", err)
	}
	return c, nil
}

// ValidateSteps implements drivers.StepChecker: a step that opens a flag to
// an audience needs that audience's rule.
func (d *Driver) ValidateSteps(config json.RawMessage, steps []drivers.RolloutStep) error {
	c, err := parseConfig(config)
	if err != nil {
		return fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	var errs []error
	for _, s := range steps {
		switch {
		case s.Name == StepInternal && c.Rules.Internal == nil:
			errs = append(errs, fmt.Errorf("step %s needs rules.internal", s.Name))
		case s.Name == StepTestPool && c.Rules.TestPool == nil:
			errs = append(errs, fmt.Errorf("step %s needs rules.test-pool", s.Name))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: flagd config: %w", drivers.ErrInvalidConfig, err)
	}
	return nil
}
