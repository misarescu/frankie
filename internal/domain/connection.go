package domain

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GitProviderKind identifies a supported git host (M11).
type GitProviderKind string

const (
	GitProviderGitHub    GitProviderKind = "github"
	GitProviderGitLab    GitProviderKind = "gitlab"
	GitProviderBitbucket GitProviderKind = "bitbucket"
)

// Valid reports whether p is a supported git provider.
func (p GitProviderKind) Valid() bool {
	switch p {
	case GitProviderGitHub, GitProviderGitLab, GitProviderBitbucket:
		return true
	}
	return false
}

// KeepsRelations says whether the git host keeps a parent and blockers on an
// issue, which a plan is made of (D174); an unknown host is given the benefit of
// the doubt.
func (p GitProviderKind) KeepsRelations() bool {
	return p == "" || p == GitProviderGitHub
}

// NoRelationsMessage is why a project on a host that keeps no relations is not
// planned or delegated.
const NoRelationsMessage = "this project's git host cannot keep a parent or blockers on an issue, which a plan is made of; write the issues one by one"

// DefaultBaseURL returns the canonical cloud web URL for p.
func (p GitProviderKind) DefaultBaseURL() string {
	switch p {
	case GitProviderGitHub:
		return "https://github.com"
	case GitProviderGitLab:
		return "https://gitlab.com"
	case GitProviderBitbucket:
		return "https://bitbucket.org"
	}
	return ""
}

// ConnectionAuthType identifies how Frankie authenticates to a git provider.
type ConnectionAuthType string

const (
	AuthTypeToken     ConnectionAuthType = "token"
	AuthTypeGitHubApp ConnectionAuthType = "github_app"
)

// ValidFor reports whether a is valid for provider p.
func (a ConnectionAuthType) ValidFor(p GitProviderKind) bool {
	switch a {
	case AuthTypeToken:
		return p.Valid()
	case AuthTypeGitHubApp:
		return p == GitProviderGitHub
	}
	return false
}

// GitConnection is a configured connection to a git provider (M11). Plaintext
// credentials never appear on this struct; encrypted bytes live in the store.
type GitConnection struct {
	ID             uuid.UUID
	Name           string
	Provider       GitProviderKind
	AuthType       ConnectionAuthType
	BaseURL        string
	APIURL         string
	AppID          *int64
	InstallationID *int64
	Username       string
	CredentialHint string
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Repository is a git repository registered under a GitConnection (M11).
type Repository struct {
	ID           uuid.UUID
	ConnectionID uuid.UUID
	FullName     string
	CloneURL     string
	BaseBranch   string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// ProjectRepository links a Project to a Repository (many-to-many in schema;
// one primary repository per project in M11 UI).
type ProjectRepository struct {
	ProjectID    uuid.UUID
	RepositoryID uuid.UUID
	IsPrimary    bool
	CreatedAt    time.Time
}

// RemoteRepository is a repository reported by a provider's listing endpoint.
type RemoteRepository struct {
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Description   string `json:"description,omitempty"`
}

// ProviderCapabilities describes what a git provider supports so save-time
// validation and the UI can flag missing features (M11).
type ProviderCapabilities struct {
	SubIssues         bool `json:"sub_issues"`
	IssueDependencies bool `json:"issue_dependencies"`
	Releases          bool `json:"releases"`
	ProviderChecks    bool `json:"provider_checks"`
	// PreviewChecks: the provider lists open change requests and takes commit
	// statuses, which the preview checks of change requests no run opened
	// need (D158).
	PreviewChecks bool          `json:"preview_checks"`
	MergeMethods  []MergeMethod `json:"merge_methods"`
	Notes         []string      `json:"notes,omitempty"`
}

// CapabilitiesFor returns the capabilities of provider p.
func CapabilitiesFor(p GitProviderKind) ProviderCapabilities {
	switch p {
	case GitProviderGitHub:
		return ProviderCapabilities{
			SubIssues:         true,
			IssueDependencies: true,
			Releases:          true,
			ProviderChecks:    true,
			PreviewChecks:     true,
			MergeMethods:      []MergeMethod{MergeSquash, MergeRebase, MergeCommit},
		}
	case GitProviderGitLab:
		return ProviderCapabilities{
			SubIssues:         false,
			IssueDependencies: true,
			Releases:          true,
			ProviderChecks:    true,
			PreviewChecks:     true,
			MergeMethods:      []MergeMethod{MergeSquash, MergeRebase, MergeCommit},
			Notes:             []string{"GitLab epics live on groups rather than repository sub-issues; issue blockers sync via issue links."},
		}
	case GitProviderBitbucket:
		return ProviderCapabilities{
			SubIssues:         false,
			IssueDependencies: false,
			Releases:          false,
			ProviderChecks:    true,
			MergeMethods:      []MergeMethod{MergeSquash, MergeCommit},
			Notes:             []string{"Bitbucket has no sub-issues or issue blockers; releases publish annotated tags instead of native releases."},
		}
	default:
		return ProviderCapabilities{}
	}
}

// TrackerRelations is what a project's issue tracker keeps of issue relations
// when the project takes its issues from a tracker connection (M19, D213) and
// not from its primary repository's git host.
type TrackerRelations struct {
	// Name is the tracker, for a message: "linear" or "jira".
	Name string
	// SubIssues says whether it keeps sub-issues.
	SubIssues bool
}

// CheckProviderProjectUsage validates what a project's config uses against the
// provider's capabilities at save time (M11). Hard incompatibilities are
// returned as errors; softer gaps are returned as warnings.
func CheckProviderProjectUsage(p GitProviderKind, mergeMethod MergeMethod, workflowTypes []string, releaseAgent bool) (warnings []string, err error) {
	return CheckProjectUsage(p, nil, mergeMethod, workflowTypes, releaseAgent)
}

// CheckProjectUsage is CheckProviderProjectUsage for a project that may take
// its issues from a tracker connection: p still decides the merge method and
// the releases, but tracker, when set, decides what issue relations the
// project's workflows may use (D213 (1), D234 (7)).
func CheckProjectUsage(p GitProviderKind, tracker *TrackerRelations, mergeMethod MergeMethod, workflowTypes []string, releaseAgent bool) (warnings []string, err error) {
	caps := CapabilitiesFor(p)
	if tracker == nil {
		warnings = append(warnings, caps.Notes...)
	}

	var errs []error
	if mergeMethod != "" && !slices.Contains(caps.MergeMethods, mergeMethod) {
		errs = append(errs, fmt.Errorf("%s does not support merge.method %q", p, mergeMethod))
	}
	switch {
	case tracker != nil:
		if !tracker.SubIssues {
			for _, t := range workflowTypes {
				if t == string(IssueEpic) || t == string(IssueStory) {
					errs = append(errs, fmt.Errorf("%s does not support sub-issues (workflows.%s is unsupported)", tracker.Name, t))
				}
			}
		}
	case !caps.SubIssues:
		for _, t := range workflowTypes {
			if t == string(IssueEpic) {
				if p == GitProviderGitLab {
					errs = append(errs, errors.New("gitlab epics live on groups, not repository sub-issues (workflows.epic is unsupported)"))
				} else {
					errs = append(errs, fmt.Errorf("%s does not support sub-issues (workflows.%s is unsupported)", p, t))
				}
			}
			if t == string(IssueStory) && p == GitProviderBitbucket {
				errs = append(errs, errors.New("bitbucket does not support sub-issues (workflows.story is unsupported)"))
			}
		}
	}
	if releaseAgent && !caps.Releases {
		warnings = append(warnings, fmt.Sprintf("%s has no native releases API; release.agent will publish annotated tags instead", p))
	}
	return warnings, errors.Join(errs...)
}

var (
	repoFullNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)+$`)
	branchNameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
)

// NormalizeConnectionURL validates and normalizes an http(s) base or API URL
// without credentials, query or fragment.
func NormalizeConnectionURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", errors.New("URL is required")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("URL %q must be an http(s) URL", raw)
	}
	if u.User != nil {
		return "", errors.New("URL must not contain embedded credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("URL must not contain query parameters or a fragment")
	}
	return s, nil
}

// ValidateRepoFullName checks a provider repository path such as owner/repo or
// group/subgroup/repo.
func ValidateRepoFullName(fullName string) error {
	if !repoFullNameRE.MatchString(fullName) || strings.Contains(fullName, "..") || strings.HasSuffix(fullName, ".git") {
		return fmt.Errorf("repository %q must be an owner/name path without .git suffix", fullName)
	}
	return nil
}

// ValidateBaseBranch checks a repository default/base branch name.
func ValidateBaseBranch(branch string) error {
	if branch == "" || len(branch) > 128 || !branchNameRE.MatchString(branch) || strings.Contains(branch, "..") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".lock") {
		return fmt.Errorf("base branch %q is invalid", branch)
	}
	return nil
}

// DefaultCloneURL derives an HTTPS git clone URL from a connection base URL and
// repository full name.
func DefaultCloneURL(baseURL, fullName string) string {
	return strings.TrimRight(baseURL, "/") + "/" + strings.TrimPrefix(fullName, "/") + ".git"
}
