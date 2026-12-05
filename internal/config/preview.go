package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// What a preview environment of a project is, in the preview stage's `preview`
// block (M20.1, D219, D260): how long it lives, how many run at once, which
// repositories it deploys and what it runs once deployed.

// PreviewRole is what a repository is to a project's previews.
type PreviewRole = domain.PreviewRole

// Preview roles: the repository's entry point people open, deployed without an
// address of its own, or never deployed.
const (
	PreviewRoleEntry    = domain.PreviewRoleEntry
	PreviewRoleDeployed = domain.PreviewRoleDeployed
	PreviewRoleNever    = domain.PreviewRoleNever
)

// Defaults and limits of the preview block.
const (
	DefaultPreviewTTL         = Duration(72 * time.Hour)
	MinPreviewTTL             = Duration(10 * time.Minute)
	MaxPreviewTTL             = Duration(720 * time.Hour)
	DefaultPreviewMaxPreviews = 2
	MaxPreviewMaxPreviews     = 10
	MaxPreviewRepos           = 20
	// DefaultPreviewEntryName names the entry point of a repository that gives a
	// url and no name.
	DefaultPreviewEntryName = "app"
)

// StagePreview is the `preview` block of the preview stage: the settings of the
// environments of a project's change requests. Its keys are not driver-specific.
type StagePreview struct {
	// TTL is how long a preview lives after its last push, "72h" by default, from
	// 10m to 720h.
	TTL Duration `json:"ttl,omitempty"`
	// MaxPreviews is how many previews run at once, 2 by default, 1 to 10; more
	// wait in the queue.
	MaxPreviews int `json:"maxPreviews,omitempty"`
	// Seed names a suite of the project's checks that runs against each deployed
	// preview (PREVIEW_URL names its entry point) before it is ready.
	Seed string `json:"seed,omitempty"`
	// Repos are the repositories a preview deploys and what each is. Empty: the
	// primary alone, as the entry point "app" at the stage's url. A repository
	// that is not listed is never deployed.
	Repos []PreviewRepo `json:"repos,omitempty"`
}

// PreviewRepo is one repository of a preview.
type PreviewRepo struct {
	Repo string `json:"repo"`
	// Name names the entry point, previewNameRE; only with URL. The first entry
	// point's host is <key>.<domain>, the others' <key>-<name>.<domain>.
	Name string `json:"name,omitempty"`
	// URL is the entry point's internal upstream, with {changeRequest} the number
	// of the preview's anchor change request. Empty: the repository is deployed
	// without an entry point of its own.
	URL string `json:"url,omitempty"`
	// Preview false never deploys the repository; a change touching only such
	// repositories gets no preview.
	Preview *bool `json:"preview,omitempty"`
}

// Never reports whether the repository is listed as never deployed.
func (r PreviewRepo) Never() bool { return r.Preview != nil && !*r.Preview }

// UpstreamFor is the entry point's upstream URL for the preview whose anchor
// change request is number n.
func (r PreviewRepo) UpstreamFor(n int) string {
	return strings.ReplaceAll(r.URL, ChangeRequestPlaceholder, fmt.Sprint(n))
}

// PreviewSettings is the stage's preview block with its defaults filled in:
// ttl 72h, maxPreviews 2 and, with no repos, the primary repository as the
// entry point "app" at the stage's url. A stage without a block gets the
// defaults. primary is the project's primary repository, the one the stage
// belongs to.
func (s Stage) PreviewSettings(primary string) StagePreview {
	var p StagePreview
	if s.Preview != nil {
		p = *s.Preview
		p.Repos = slices.Clone(p.Repos)
	}
	if p.TTL == 0 {
		p.TTL = DefaultPreviewTTL
	}
	if p.MaxPreviews == 0 {
		p.MaxPreviews = DefaultPreviewMaxPreviews
	}
	if len(p.Repos) == 0 {
		p.Repos = []PreviewRepo{{Repo: primary, Name: DefaultPreviewEntryName, URL: s.URL}}
	}
	for i := range p.Repos {
		if p.Repos[i].URL != "" && p.Repos[i].Name == "" {
			p.Repos[i].Name = DefaultPreviewEntryName
		}
	}
	return p
}

// Role is what repo is to the preview, by full name (case-insensitive): the
// entry point when it has a url, deployed when it is listed without one, never
// when it is listed as preview: false or not listed. It is meant for settings
// that PreviewSettings filled in.
func (p StagePreview) Role(repo string) PreviewRole {
	for _, r := range p.Repos {
		if !strings.EqualFold(r.Repo, repo) {
			continue
		}
		switch {
		case r.Never():
			return PreviewRoleNever
		case r.URL != "":
			return PreviewRoleEntry
		}
		return PreviewRoleDeployed
	}
	return PreviewRoleNever
}

// Entries are the repositories with an entry point, in the order listed: the
// first one's host is <key>.<domain>.
func (p StagePreview) Entries() []PreviewRepo {
	var out []PreviewRepo
	for _, r := range p.Repos {
		if r.URL != "" && !r.Never() {
			out = append(out, r)
		}
	}
	return out
}

// Deployed are the repositories a preview deploys, entry points and not, in the
// order listed.
func (p StagePreview) Deployed() []PreviewRepo {
	var out []PreviewRepo
	for _, r := range p.Repos {
		if !r.Never() {
			out = append(out, r)
		}
	}
	return out
}

// EnvironmentsEnabled reports whether the project's change requests get preview
// environments: previewChecks, kept from D158 as an alias, turns them off with
// "off"; "auto", "human" or unset leave them on.
func (p Project) EnvironmentsEnabled() bool { return p.PreviewChecksMode() != PreviewChecksOff }

// validatePreview checks the preview block of the stage at without its driver or
// the project's repositories: bounds, names and urls, and that a preview has an
// entry point.
func (s Stage) validatePreview(at string) []error {
	p := s.Preview
	if p == nil {
		return nil
	}
	var errs []error
	if p.TTL < 0 || (p.TTL != 0 && (p.TTL < MinPreviewTTL || p.TTL > MaxPreviewTTL)) {
		errs = append(errs, fmt.Errorf("%s: preview.ttl %s must be from %s to %s", at, time.Duration(p.TTL), time.Duration(MinPreviewTTL), time.Duration(MaxPreviewTTL)))
	}
	if p.MaxPreviews < 0 || p.MaxPreviews > MaxPreviewMaxPreviews {
		errs = append(errs, fmt.Errorf("%s: preview.maxPreviews %d must be from 1 to %d", at, p.MaxPreviews, MaxPreviewMaxPreviews))
	}
	if p.Seed != "" && !ValidSuiteName(p.Seed) {
		errs = append(errs, fmt.Errorf("%s: preview.seed %q is not a suite name", at, p.Seed))
	}
	if len(p.Repos) > MaxPreviewRepos {
		errs = append(errs, fmt.Errorf("%s: preview.repos lists %d repositories, at most %d", at, len(p.Repos), MaxPreviewRepos))
	}
	repos := map[string]bool{}
	names := map[string]bool{}
	entries := 0
	for i, r := range p.Repos {
		rat := fmt.Sprintf("%s: preview.repos[%d]", at, i)
		switch {
		case r.Repo == "":
			errs = append(errs, fmt.Errorf("%s: repo is required", rat))
		case repos[strings.ToLower(r.Repo)]:
			errs = append(errs, fmt.Errorf("%s: repo %q is listed twice", rat, r.Repo))
		}
		repos[strings.ToLower(r.Repo)] = true
		if r.Never() {
			if r.URL != "" || r.Name != "" {
				errs = append(errs, fmt.Errorf("%s: %q is never deployed (preview: false), so it has no url or name", rat, r.Repo))
			}
			continue
		}
		if r.URL == "" {
			if r.Name != "" {
				errs = append(errs, fmt.Errorf("%s: name %q needs a url: only an entry point has a name", rat, r.Name))
			}
			continue
		}
		entries++
		name := r.Name
		if name == "" {
			name = DefaultPreviewEntryName
		}
		switch {
		case !domain.ValidPreviewName(name):
			errs = append(errs, fmt.Errorf("%s: name %q must be a lowercase letter then letters and digits, at most %d characters", rat, name, domain.MaxPreviewNameLength))
		case names[name]:
			errs = append(errs, fmt.Errorf("%s: entry point name %q is used twice", rat, name))
		}
		names[name] = true
		if err := validateStageURL(r.UpstreamFor(1)); err != nil {
			errs = append(errs, fmt.Errorf("%s: url: %w", rat, err))
		}
	}
	if len(p.Repos) == 0 {
		if s.URL == "" {
			errs = append(errs, fmt.Errorf("%s: a preview needs an entry point: give the stage a url or preview.repos with one", at))
		}
	} else if entries == 0 {
		errs = append(errs, fmt.Errorf("%s: preview.repos has no entry point: give one repository a url", at))
	}
	return errs
}

// ValidatePreviewRepos checks that the repositories the stage's preview block
// lists are repositories of the project, by full name (case-insensitive).
func ValidatePreviewRepos(s Stage, projectRepos []string) error {
	if s.Preview == nil {
		return nil
	}
	var errs []error
	for i, r := range s.Preview.Repos {
		if r.Repo != "" && !slices.ContainsFunc(projectRepos, func(m string) bool { return strings.EqualFold(m, r.Repo) }) {
			errs = append(errs, fmt.Errorf("stages.%s: preview.repos[%d]: %q is not a repository of the project", s.Name, i, r.Repo))
		}
	}
	return errors.Join(errs...)
}
