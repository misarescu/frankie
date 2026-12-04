// Package connectors defines the provider-neutral git host interface and
// routes repository operations to GitHub, GitLab, or Bitbucket connections (M11).
package connectors

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// HTTPStatusError is implemented by provider HTTP errors so control-plane code
// can inspect status codes without importing provider packages (invariant 7).
type HTTPStatusError interface {
	error
	StatusCode() int
}

// Provider is the unified git host interface implemented by the GitHub,
// GitLab, and Bitbucket connectors as well as Router. Their issues are read
// and written through IssueHost, which a project's tracker wraps (D230).
type Provider interface {
	ProviderKind() domain.GitProviderKind
	Authorizer(ctx context.Context) (func(*http.Request), error)
	TestConnection(ctx context.Context) (string, error)
	ListRepositories(ctx context.Context) ([]domain.RemoteRepository, error)
	CommitURL(repo, sha string) string

	OpenPullRequest(ctx context.Context, repo, head, base, title, body string) (domain.OpenedChangeRequest, error)
	ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error)
	MergeChangeRequest(ctx context.Context, repo string, number int, req domain.MergeRequest) (string, error)
	CloseChangeRequest(ctx context.Context, repo string, number int, comment string) error
	CommitStatus(ctx context.Context, repo, sha string) (domain.CommitStatus, error)
	// ListOpenChangeRequests lists the open change requests of repo, newest
	// first, and SetCommitStatus sets the status context of sha (pending,
	// success or failure) with a description and a link: the preview checks
	// of change requests no run opened use both (D158). A provider that has
	// neither returns domain.ErrProviderUnsupported.
	ListOpenChangeRequests(ctx context.Context, repo string) ([]domain.OpenChangeRequest, error)
	SetCommitStatus(ctx context.Context, repo, sha, statusContext string, state domain.CheckState, description, targetURL string) error
	CheckLog(ctx context.Context, repo string, check domain.Check, limits domain.CILogLimits) (string, error)
	ResolveRef(ctx context.Context, repo, ref string) (string, error)
	BranchHead(ctx context.Context, repo, branch string) (sha string, found bool, err error)
	FileAt(ctx context.Context, repo, path, ref string) (content []byte, found bool, err error)
	ReadFile(ctx context.Context, repo, path, ref string) (domain.RepoFile, bool, error)
	WriteFile(ctx context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error)
	// CommitFiles writes files as one commit on a new branch cut from base and
	// returns the commit; a branch that exists is domain.ErrBranchExists (D169).
	CommitFiles(ctx context.Context, repo, branch, base string, files []domain.FileChange, message string) (string, error)
	FileCommits(ctx context.Context, repo, path, branch string, limit int) ([]domain.Commit, error)
	Compare(ctx context.Context, repo, base, head string) (files []domain.ChangedFile, complete bool, err error)
	ListFiles(ctx context.Context, repo, sha string) (paths []string, complete bool, err error)
	CreateRelease(ctx context.Context, repo string, in domain.NewProviderRelease) (string, error)
}

// IssueHost is the issue half of a git host's connector: the GitHub, GitLab and
// Bitbucket clients implement it beside Provider, and the git host tracker
// (internal/tracker) wraps it for one repository.
type IssueHost interface {
	ProviderKind() domain.GitProviderKind
	ListLabeledIssues(ctx context.Context, repo, label string) ([]domain.ExternalIssue, error)
	SubIssues(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error)
	BlockedBy(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error)
	Get(ctx context.Context, ref string) (domain.ExternalIssue, error)
	UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error
	CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error)
	Comment(ctx context.Context, ref, body string) error
	// UpdateIssueBody replaces an issue's text when it is unchanged since ifUpdatedAt,
	// else returns a *domain.IssueChangedError (D153). Bitbucket returns
	// domain.ErrBodyUpdateUnsupported.
	UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error)
}

type fallbackRepoKey struct{}

// WithFallbackRepo attaches a registered repository name to ctx so Router can
// resolve companion repositories (such as a project's GitOps repo) using the
// subject project's connection when the target repo itself is not registered.
func WithFallbackRepo(ctx context.Context, repo string) context.Context {
	if strings.TrimSpace(repo) == "" {
		return ctx
	}
	return context.WithValue(ctx, fallbackRepoKey{}, strings.TrimSpace(repo))
}

// FallbackRepo returns the fallback repository name attached to ctx, if any.
func FallbackRepo(ctx context.Context) string {
	v, _ := ctx.Value(fallbackRepoKey{}).(string)
	return v
}

// ParseIssueRef extracts the repository full name and issue number from a
// GitHub, GitLab, or Bitbucket issue URL.
//
// Supported forms:
//   - GitHub / Bitbucket: https://<host>/<owner>/<repo>/issues/<N>
//   - GitLab:             https://<host>/<group>[/<subgroup>...]/<repo>/-/issues/<N>
//     or .../-/work_items/<N>, the web_url gitlab.com returns for new issues
func ParseIssueRef(ref string) (repo string, number int, ok bool) {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || u.Path == "" {
		return "", 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	// GitLab: <repo parts...> / "-" / "issues" or "work_items" / <N>
	for i := 2; i+2 < len(parts); i++ {
		if parts[i] == "-" && (parts[i+1] == "issues" || parts[i+1] == "work_items") && i+2 == len(parts)-1 {
			n, err := strconv.Atoi(parts[i+2])
			if err != nil || n < 1 {
				return "", 0, false
			}
			repo := strings.Join(parts[:i], "/")
			if repo == "" {
				return "", 0, false
			}
			return repo, n, true
		}
	}
	// GitHub / Bitbucket: <owner> / <repo> / "issues" / <N>
	if len(parts) == 4 && parts[2] == "issues" && parts[0] != "" && parts[1] != "" {
		n, err := strconv.Atoi(parts[3])
		if err != nil || n < 1 {
			return "", 0, false
		}
		return parts[0] + "/" + parts[1], n, true
	}
	return "", 0, false
}

// IssueNumber extracts the issue number from any supported provider issue URL.
func IssueNumber(ref string) (int, bool) {
	_, n, ok := ParseIssueRef(ref)
	return n, ok
}
