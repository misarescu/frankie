// Package router resolves per-repository git host connections from Postgres
// and routes Provider and gitproxy.Resolver calls to GitHub, GitLab, or
// Bitbucket (M11).
package router

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/bitbucket"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/connectors/gitlab"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
)

var (
	_ connectors.Provider = (*Router)(nil)
	_ gitproxy.Resolver   = (*Router)(nil)
)

type cachedProvider struct {
	updatedAt time.Time
	provider  connectors.Provider
}

// Router dispatches git and issue operations to the connection that owns each
// repository. Connections and decrypted clients are cached by (id, updated_at)
// so credential rotations take effect immediately without restarting.
type Router struct {
	store    *store.Store
	box      *secrets.Box
	fallback connectors.Provider

	mu    sync.Mutex
	cache map[uuid.UUID]cachedProvider
}

// New returns a Router backed by Postgres and encrypted credentials. fallback
// may be nil; when set it serves unregistered repositories (e.g. legacy tests).
func New(st *store.Store, box *secrets.Box, fallback connectors.Provider) *Router {
	return &Router{
		store:    st,
		box:      box,
		fallback: fallback,
		cache:    make(map[uuid.UUID]cachedProvider),
	}
}

// BuildProvider constructs a concrete Provider client from a connection's
// metadata and plaintext credential.
func BuildProvider(conn domain.GitConnection, credential string) (connectors.Provider, error) {
	switch conn.Provider {
	case domain.GitProviderGitHub:
		switch conn.AuthType {
		case domain.AuthTypeGitHubApp:
			if conn.AppID == nil || conn.InstallationID == nil {
				return nil, errors.New("router: github_app connection missing app_id or installation_id")
			}
			return github.NewAppClient(*conn.AppID, *conn.InstallationID, []byte(credential), conn.BaseURL, conn.APIURL)
		case domain.AuthTypeToken:
			return github.NewClientWithWebURL(credential, conn.BaseURL, conn.APIURL), nil
		default:
			return nil, fmt.Errorf("router: unsupported github auth type %q", conn.AuthType)
		}
	case domain.GitProviderGitLab:
		return gitlab.NewClient(credential, conn.BaseURL, conn.APIURL), nil
	case domain.GitProviderBitbucket:
		return bitbucket.NewClient(conn.Username, credential, conn.BaseURL, conn.APIURL), nil
	default:
		return nil, fmt.Errorf("router: unsupported git provider %q", conn.Provider)
	}
}

// ProviderForRecord returns a cached or newly constructed Provider for rec.
func (r *Router) ProviderForRecord(rec store.GitConnectionRecord) (connectors.Provider, error) {
	r.mu.Lock()
	if c, ok := r.cache[rec.ID]; ok && c.updatedAt.Equal(rec.UpdatedAt) {
		r.mu.Unlock()
		return c.provider, nil
	}
	r.mu.Unlock()

	if r.box == nil {
		return nil, errors.New("router: credentials encryption key is not configured")
	}
	cred, err := r.box.Decrypt(rec.EncryptedCredential)
	if err != nil {
		return nil, fmt.Errorf("router: decrypt connection %q: %w", rec.Name, err)
	}
	prov, err := BuildProvider(rec.GitConnection, string(cred))
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.cache[rec.ID] = cachedProvider{updatedAt: rec.UpdatedAt, provider: prov}
	r.mu.Unlock()
	return prov, nil
}

// ProviderForConnection loads a connection from Postgres and returns its client.
func (r *Router) ProviderForConnection(ctx context.Context, connID uuid.UUID) (connectors.Provider, error) {
	if r.store == nil {
		return nil, errors.New("router: store is not configured")
	}
	rec, err := r.store.GetGitConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	return r.ProviderForRecord(rec)
}

// ProviderForRepo resolves the connection owning repo (or the context's
// fallback repo when deploying to a companion GitOps repository).
func (r *Router) ProviderForRepo(ctx context.Context, repo string) (connectors.Provider, error) {
	if r.store != nil {
		if dbRepo, err := r.store.GetRepositoryByFullName(ctx, repo); err == nil {
			return r.ProviderForConnection(ctx, dbRepo.ConnectionID)
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if fb := connectors.FallbackRepo(ctx); fb != "" && !strings.EqualFold(fb, repo) {
			if dbRepo, err := r.store.GetRepositoryByFullName(ctx, fb); err == nil {
				return r.ProviderForConnection(ctx, dbRepo.ConnectionID)
			} else if !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		}
	}
	if r.fallback != nil {
		return r.fallback, nil
	}
	return nil, fmt.Errorf("router: no git connection registered for repository %q", repo)
}

func (r *Router) providerForRef(ctx context.Context, ref string) (connectors.Provider, error) {
	repo, _, ok := connectors.ParseIssueRef(ref)
	if !ok {
		if r.fallback != nil {
			return r.fallback, nil
		}
		return nil, fmt.Errorf("router: cannot determine repository from issue ref %q", ref)
	}
	return r.ProviderForRepo(ctx, repo)
}

// Upstream implements gitproxy.Resolver for sandbox git-over-HTTPS traffic.
func (r *Router) Upstream(ctx context.Context, repo string) (gitproxy.Upstream, error) {
	if r.store != nil {
		dbRepo, err := r.store.GetRepositoryByFullName(ctx, repo)
		if err == nil {
			u, err := url.Parse(dbRepo.CloneURL)
			if err != nil {
				return gitproxy.Upstream{}, fmt.Errorf("router: parse clone URL for %s: %w", repo, err)
			}
			prov, err := r.ProviderForConnection(ctx, dbRepo.ConnectionID)
			if err != nil {
				return gitproxy.Upstream{}, err
			}
			auth, err := prov.Authorizer(ctx)
			if err != nil {
				return gitproxy.Upstream{}, err
			}
			return gitproxy.Upstream{URL: u, Authorize: auth}, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return gitproxy.Upstream{}, err
		}
	}
	if r.fallback != nil {
		u, err := url.Parse("https://github.com/" + strings.TrimPrefix(repo, "/") + ".git")
		if err != nil {
			return gitproxy.Upstream{}, err
		}
		auth, err := r.fallback.Authorizer(ctx)
		if err != nil {
			return gitproxy.Upstream{}, err
		}
		return gitproxy.Upstream{URL: u, Authorize: auth}, nil
	}
	return gitproxy.Upstream{}, fmt.Errorf("router: repository %q is not configured", repo)
}

// RepoProviderKind returns the git host of the connection that owns repo.
func (r *Router) RepoProviderKind(ctx context.Context, repo string) (domain.GitProviderKind, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.ProviderKind(), nil
}

// ProviderKind returns the fallback provider kind or GitHub by default.
func (r *Router) ProviderKind() domain.GitProviderKind {
	if r.fallback != nil {
		return r.fallback.ProviderKind()
	}
	return domain.GitProviderGitHub
}

// Authorizer delegates to fallback when invoked without a repository context.
func (r *Router) Authorizer(ctx context.Context) (func(*http.Request), error) {
	if r.fallback != nil {
		return r.fallback.Authorizer(ctx)
	}
	return nil, errors.New("router: Authorizer requires a repository; use Upstream")
}

// TestConnection delegates to fallback when invoked without a connection ID.
func (r *Router) TestConnection(ctx context.Context) (string, error) {
	if r.fallback != nil {
		return r.fallback.TestConnection(ctx)
	}
	return "", errors.New("router: TestConnection requires a specific connection")
}

// ListRepositories delegates to fallback when invoked without a connection ID.
func (r *Router) ListRepositories(ctx context.Context) ([]domain.RemoteRepository, error) {
	if r.fallback != nil {
		return r.fallback.ListRepositories(ctx)
	}
	return nil, errors.New("router: ListRepositories requires a specific connection")
}

// CommitURL returns the commit web URL for repo using its registered connection.
func (r *Router) CommitURL(repo, sha string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if p, err := r.ProviderForRepo(ctx, repo); err == nil {
		return p.CommitURL(repo, sha)
	}
	return "https://github.com/" + strings.TrimPrefix(repo, "/") + "/commit/" + sha
}

func (r *Router) OpenPullRequest(ctx context.Context, repo, head, base, title, body string) (domain.OpenedChangeRequest, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return domain.OpenedChangeRequest{}, err
	}
	return p.OpenPullRequest(ctx, repo, head, base, title, body)
}

func (r *Router) ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.ChangeRequestStatus(ctx, repo, number)
}

func (r *Router) MergeChangeRequest(ctx context.Context, repo string, number int, req domain.MergeRequest) (string, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.MergeChangeRequest(ctx, repo, number, req)
}

func (r *Router) CloseChangeRequest(ctx context.Context, repo string, number int, comment string) error {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return err
	}
	return p.CloseChangeRequest(ctx, repo, number, comment)
}

func (r *Router) CommitStatus(ctx context.Context, repo, sha string) (domain.CommitStatus, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return domain.CommitStatus{}, err
	}
	return p.CommitStatus(ctx, repo, sha)
}

func (r *Router) ListOpenChangeRequests(ctx context.Context, repo string) ([]domain.OpenChangeRequest, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return p.ListOpenChangeRequests(ctx, repo)
}

func (r *Router) SetCommitStatus(ctx context.Context, repo, sha, statusContext string, state domain.CheckState, description, targetURL string) error {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return err
	}
	return p.SetCommitStatus(ctx, repo, sha, statusContext, state, description, targetURL)
}

func (r *Router) CheckLog(ctx context.Context, repo string, check domain.Check, limits domain.CILogLimits) (string, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.CheckLog(ctx, repo, check, limits)
}

func (r *Router) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.ResolveRef(ctx, repo, ref)
}

func (r *Router) BranchHead(ctx context.Context, repo, branch string) (string, bool, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", false, err
	}
	return p.BranchHead(ctx, repo, branch)
}

func (r *Router) FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	return p.FileAt(ctx, repo, path, ref)
}

func (r *Router) ReadFile(ctx context.Context, repo, path, ref string) (domain.RepoFile, bool, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return domain.RepoFile{}, false, err
	}
	return p.ReadFile(ctx, repo, path, ref)
}

func (r *Router) WriteFile(ctx context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.WriteFile(ctx, repo, path, branch, content, blobSHA, message)
}

func (r *Router) CommitFiles(ctx context.Context, repo, branch, base string, files []domain.FileChange, message string) (string, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.CommitFiles(ctx, repo, branch, base, files, message)
}

func (r *Router) FileCommits(ctx context.Context, repo, path, branch string, limit int) ([]domain.Commit, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return p.FileCommits(ctx, repo, path, branch, limit)
}

func (r *Router) Compare(ctx context.Context, repo, base, head string) ([]domain.ChangedFile, bool, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	return p.Compare(ctx, repo, base, head)
}

func (r *Router) ListFiles(ctx context.Context, repo, sha string) ([]string, bool, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	return p.ListFiles(ctx, repo, sha)
}

func (r *Router) CreateRelease(ctx context.Context, repo string, in domain.NewProviderRelease) (string, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return p.CreateRelease(ctx, repo, in)
}

func (r *Router) ListLabeledIssues(ctx context.Context, repo, label string) ([]domain.ExternalIssue, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return p.ListLabeledIssues(ctx, repo, label)
}

func (r *Router) SubIssues(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return p.SubIssues(ctx, repo, number)
}

func (r *Router) BlockedBy(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return p.BlockedBy(ctx, repo, number)
}

func (r *Router) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	p, err := r.providerForRef(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	return p.Get(ctx, ref)
}

func (r *Router) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	p, err := r.providerForRef(ctx, ref)
	if err != nil {
		return err
	}
	return p.UpdateStatus(ctx, ref, status)
}

func (r *Router) CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	p, err := r.ProviderForRepo(ctx, repo)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	return p.CreateIssue(ctx, repo, in)
}

func (r *Router) UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	p, err := r.providerForRef(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	return p.UpdateIssueBody(ctx, ref, body, ifUpdatedAt)
}

func (r *Router) Comment(ctx context.Context, ref, body string) error {
	p, err := r.providerForRef(ctx, ref)
	if err != nil {
		return err
	}
	return p.Comment(ctx, ref, body)
}
