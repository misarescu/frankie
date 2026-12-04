package tracker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// ErrFilterUnsupported reports a Query.Filter handed to a tracker without
// Capabilities.Filter: git hosts take issues by label only.
var ErrFilterUnsupported = errors.New("the tracker does not take a filter")

// gitHost is a git host's issue tracker, bound to one repository (D230 (2)). It
// wraps the host connector's issue methods; Ref-addressed calls go to the
// connector as they are.
type gitHost struct {
	host connectors.IssueHost
	repo string
}

// NewGitHost returns the tracker of repo's issues on host.
func NewGitHost(host connectors.IssueHost, repo string) Tracker {
	return &gitHost{host: host, repo: repo}
}

func (g *gitHost) Kind() Kind { return Kind(g.host.ProviderKind()) }

func (g *gitHost) Scope() string { return g.repo }

func (g *gitHost) Capabilities() Capabilities {
	kind := g.host.ProviderKind()
	c := domain.CapabilitiesFor(kind)
	return Capabilities{
		SubIssues:  c.SubIssues,
		Blockers:   c.IssueDependencies,
		BodyUpdate: kind != domain.GitProviderBitbucket, // D153
	}
}

func (g *gitHost) List(ctx context.Context, q Query) ([]domain.ExternalIssue, error) {
	if q.Filter != "" {
		return nil, ErrFilterUnsupported
	}
	return g.host.ListLabeledIssues(ctx, g.repo, q.Label)
}

func (g *gitHost) Children(ctx context.Context, parent domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	return g.host.SubIssues(ctx, parent.Scope, parent.Number)
}

func (g *gitHost) BlockedBy(ctx context.Context, issue domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	return g.host.BlockedBy(ctx, issue.Scope, issue.Number)
}

func (g *gitHost) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	return g.host.Get(ctx, ref)
}

func (g *gitHost) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	return g.host.UpdateStatus(ctx, ref, status)
}

func (g *gitHost) Comment(ctx context.Context, ref, body string) error {
	return g.host.Comment(ctx, ref, body)
}

func (g *gitHost) CreateIssue(ctx context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	return g.host.CreateIssue(ctx, g.repo, in)
}

func (g *gitHost) UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	return g.host.UpdateIssueBody(ctx, ref, body, ifUpdatedAt)
}

// PrimaryRepos finds a project's primary repository; *store.Store satisfies it.
type PrimaryRepos interface {
	GetPrimaryRepoForProject(ctx context.Context, projectID uuid.UUID) (store.ActiveProjectRepo, error)
}

// IssueHosts finds the connection owning a repository; the connection router
// satisfies it.
type IssueHosts interface {
	IssueHostForRepo(ctx context.Context, repo string) (connectors.IssueHost, error)
}

// Named finds the tracker a project names with a tracker connection. ok is
// false for a project that names none, which then takes its issues from its
// primary repository's git host.
type Named interface {
	ForProject(ctx context.Context, projectID uuid.UUID) (t Tracker, ok bool, err error)
}

// HostResolver is the Resolver: a project's named tracker connection, else its
// primary repository's git host (D213 (1), D230).
type HostResolver struct {
	Repos PrimaryRepos
	Hosts IssueHosts
	// Named, when set, is asked first.
	Named Named
}

var _ Resolver = (*HostResolver)(nil)

// ForProject returns the tracker of a project's issues.
func (r *HostResolver) ForProject(ctx context.Context, projectID uuid.UUID) (Tracker, error) {
	if r.Named != nil {
		t, ok, err := r.Named.ForProject(ctx, projectID)
		if err != nil {
			return nil, fmt.Errorf("tracker of project %s: %w", projectID, err)
		}
		if ok {
			return t, nil
		}
	}
	repo, err := r.Repos.GetPrimaryRepoForProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("primary repository of project %s: %w", projectID, err)
	}
	host, err := r.Hosts.IssueHostForRepo(ctx, repo.FullName)
	if err != nil {
		return nil, fmt.Errorf("git host of %s: %w", repo.FullName, err)
	}
	return NewGitHost(host, repo.FullName), nil
}
