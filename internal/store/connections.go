package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

var (
	// ErrConnectionInUse is returned when attempting to delete a git connection
	// that still owns one or more repositories.
	ErrConnectionInUse = errors.New("store: git connection still has repositories")
)

// GitConnectionRecord wraps domain.GitConnection with the encrypted credential
// payload stored in Postgres and its attached repository count. API handlers
// must never serialize EncryptedCredential.
type GitConnectionRecord struct {
	domain.GitConnection
	RepositoryCount     int
	EncryptedCredential []byte
	// EncryptedWebhookSecret is the connection's webhook secret under the
	// same key as the credential; empty until one is set (D155).
	EncryptedWebhookSecret []byte
}

// WebhookSecretSet reports whether a webhook secret is stored.
func (r GitConnectionRecord) WebhookSecretSet() bool { return len(r.EncryptedWebhookSecret) > 0 }

// NewGitConnection is the input to CreateGitConnection.
type NewGitConnection struct {
	Name                string
	Provider            domain.GitProviderKind
	AuthType            domain.ConnectionAuthType
	BaseURL             string
	APIURL              string
	AppID               *int64
	InstallationID      *int64
	Username            string
	EncryptedCredential []byte
	CredentialHint      string
	CreatedBy           string
}

// UpdateGitConnectionParams updates a git connection's metadata and optionally
// replaces its encrypted credential when EncryptedCredential is non-empty.
type UpdateGitConnectionParams struct {
	ID                  uuid.UUID
	Name                string
	BaseURL             string
	APIURL              string
	AppID               *int64
	InstallationID      *int64
	Username            string
	EncryptedCredential []byte
	CredentialHint      string
}

// RepositoryDetail combines a repository with its connection and the projects
// it is linked to, if any: a repository can belong to several (D190).
type RepositoryDetail struct {
	domain.Repository
	ConnectionName     string
	ConnectionProvider domain.GitProviderKind
	// Projects are the projects that link it, by name.
	Projects []RepositoryProject
}

// RepositoryProject is a project a repository is linked to, with what deleting
// the repository touches there: the project is removed with its last
// repository only when it has no issues and no releases (DeleteRepository).
type RepositoryProject struct {
	ID        uuid.UUID
	Name      string
	KeyPrefix string
	// Primary is whether the repository is this project's primary one: the
	// repository is the primary of at most one project (D190).
	Primary         bool
	IssueCount      int64
	ReleaseCount    int64
	RepositoryCount int64
}

// NewRepository is the input to CreateRepositoryWithProject.
type NewRepository struct {
	ConnectionID     uuid.UUID
	FullName         string
	CloneURL         string
	BaseBranch       string
	ProjectName      string
	ProjectKeyPrefix string
	// By is who registers it. With a project that has a repository already, the
	// new one joins it as a non-primary one and the change is recorded under this
	// name (D172).
	By string
}

// UpdateRepositoryParams updates mutable fields on a repository.
type UpdateRepositoryParams struct {
	ID           uuid.UUID
	ConnectionID uuid.UUID
	CloneURL     string
	BaseBranch   string
}

// ActiveProjectRepo describes a repository linked to a project and its provider.
type ActiveProjectRepo struct {
	ProjectID        uuid.UUID
	ProjectName      string
	ProjectKeyPrefix string
	RepositoryID     uuid.UUID
	ConnectionID     uuid.UUID
	FullName         string
	CloneURL         string
	BaseBranch       string
	// Primary is whether it is the project's primary repository.
	Primary bool
	// Position is its place in the project's declared order (D172).
	Position int
	Provider domain.GitProviderKind
}

// HelmRepoSeed describes a legacy Helm repository entry to seed once on upgrade.
type HelmRepoSeed struct {
	FullName   string
	KeyPrefix  string
	BaseBranch string
	CloneURL   string
}

const helmReposBootstrapKey = "helm_repos"

func resolveBaseURL(p domain.GitProviderKind, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = p.DefaultBaseURL()
	}
	return domain.NormalizeConnectionURL(raw)
}

func resolveAPIURL(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return domain.NormalizeConnectionURL(raw)
}

// CreateGitConnection inserts a new git host connection.
func (s *Store) CreateGitConnection(ctx context.Context, in NewGitConnection) (GitConnectionRecord, error) {
	if !in.Provider.Valid() {
		return GitConnectionRecord{}, fmt.Errorf("store: create git connection: invalid provider %q", in.Provider)
	}
	if !in.AuthType.ValidFor(in.Provider) {
		return GitConnectionRecord{}, fmt.Errorf("store: create git connection: invalid auth_type %q for %q", in.AuthType, in.Provider)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return GitConnectionRecord{}, fmt.Errorf("store: create git connection: name is required")
	}
	baseURL, err := resolveBaseURL(in.Provider, in.BaseURL)
	if err != nil {
		return GitConnectionRecord{}, fmt.Errorf("store: create git connection: %w", err)
	}
	apiURL, err := resolveAPIURL(in.APIURL)
	if err != nil {
		return GitConnectionRecord{}, fmt.Errorf("store: create git connection: api_url: %w", err)
	}
	row, err := s.q.CreateGitConnection(ctx, db.CreateGitConnectionParams{
		ID:                  domain.NewID(),
		Name:                name,
		Provider:            string(in.Provider),
		AuthType:            string(in.AuthType),
		BaseUrl:             baseURL,
		ApiUrl:              apiURL,
		AppID:               in.AppID,
		InstallationID:      in.InstallationID,
		Username:            strings.TrimSpace(in.Username),
		EncryptedCredential: in.EncryptedCredential,
		CredentialHint:      in.CredentialHint,
		CreatedBy:           in.CreatedBy,
	})
	if err != nil {
		return GitConnectionRecord{}, mapErr("create git connection", err)
	}
	return connectionFromDB(row, 0), nil
}

// GetGitConnection loads a git connection by ID.
func (s *Store) GetGitConnection(ctx context.Context, id uuid.UUID) (GitConnectionRecord, error) {
	row, err := s.q.GetGitConnection(ctx, id)
	if err != nil {
		return GitConnectionRecord{}, mapErr("get git connection", err)
	}
	count, err := s.q.CountRepositoriesByConnection(ctx, id)
	if err != nil {
		return GitConnectionRecord{}, mapErr("count connection repositories", err)
	}
	return connectionFromDB(row, int(count)), nil
}

// GetGitConnectionByName loads a git connection by unique name.
func (s *Store) GetGitConnectionByName(ctx context.Context, name string) (GitConnectionRecord, error) {
	row, err := s.q.GetGitConnectionByName(ctx, name)
	if err != nil {
		return GitConnectionRecord{}, mapErr("get git connection by name", err)
	}
	count, err := s.q.CountRepositoriesByConnection(ctx, row.ID)
	if err != nil {
		return GitConnectionRecord{}, mapErr("count connection repositories", err)
	}
	return connectionFromDB(row, int(count)), nil
}

// ListGitConnections lists all git connections ordered by creation time.
func (s *Store) ListGitConnections(ctx context.Context) ([]GitConnectionRecord, error) {
	rows, err := s.q.ListGitConnections(ctx)
	if err != nil {
		return nil, mapErr("list git connections", err)
	}
	out := make([]GitConnectionRecord, len(rows))
	for i, r := range rows {
		out[i] = GitConnectionRecord{
			GitConnection: domain.GitConnection{
				ID:             r.ID,
				Name:           r.Name,
				Provider:       domain.GitProviderKind(r.Provider),
				AuthType:       domain.ConnectionAuthType(r.AuthType),
				BaseURL:        r.BaseUrl,
				APIURL:         r.ApiUrl,
				AppID:          r.AppID,
				InstallationID: r.InstallationID,
				Username:       r.Username,
				CredentialHint: r.CredentialHint,
				CreatedBy:      r.CreatedBy,
				CreatedAt:      r.CreatedAt,
				UpdatedAt:      r.UpdatedAt,
			},
			RepositoryCount:        int(r.RepositoryCount),
			EncryptedCredential:    r.EncryptedCredential,
			EncryptedWebhookSecret: r.WebhookSecretCiphertext,
		}
	}
	return out, nil
}

// UpdateGitConnection updates a connection's metadata and optionally rotates
// its credential. Provider and AuthType are immutable.
func (s *Store) UpdateGitConnection(ctx context.Context, in UpdateGitConnectionParams) (GitConnectionRecord, error) {
	var out GitConnectionRecord
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetGitConnection(ctx, in.ID)
		if err != nil {
			return mapErr("get git connection", err)
		}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = cur.Name
		}
		baseURL := cur.BaseUrl
		if strings.TrimSpace(in.BaseURL) != "" {
			baseURL, err = resolveBaseURL(domain.GitProviderKind(cur.Provider), in.BaseURL)
			if err != nil {
				return fmt.Errorf("store: update git connection: %w", err)
			}
		}
		apiURL, err := resolveAPIURL(in.APIURL)
		if err != nil {
			return fmt.Errorf("store: update git connection: api_url: %w", err)
		}
		appID := cur.AppID
		if in.AppID != nil {
			appID = in.AppID
		}
		instID := cur.InstallationID
		if in.InstallationID != nil {
			instID = in.InstallationID
		}
		username := strings.TrimSpace(in.Username)
		enc := cur.EncryptedCredential
		hint := cur.CredentialHint
		if len(in.EncryptedCredential) > 0 {
			enc = in.EncryptedCredential
			hint = in.CredentialHint
		}
		updated, err := q.UpdateGitConnection(ctx, db.UpdateGitConnectionParams{
			ID:                  in.ID,
			Name:                name,
			BaseUrl:             baseURL,
			ApiUrl:              apiURL,
			AppID:               appID,
			InstallationID:      instID,
			Username:            username,
			EncryptedCredential: enc,
			CredentialHint:      hint,
		})
		if err != nil {
			return mapErr("update git connection", err)
		}
		count, err := q.CountRepositoriesByConnection(ctx, in.ID)
		if err != nil {
			return mapErr("count connection repositories", err)
		}
		out = connectionFromDB(updated, int(count))
		return nil
	})
	return out, err
}

// DeleteGitConnection deletes a connection if no repositories reference it.
func (s *Store) DeleteGitConnection(ctx context.Context, id uuid.UUID) error {
	count, err := s.q.CountRepositoriesByConnection(ctx, id)
	if err != nil {
		return mapErr("count connection repositories", err)
	}
	if count > 0 {
		return fmt.Errorf("store: delete git connection: %w", ErrConnectionInUse)
	}
	n, err := s.q.DeleteGitConnection(ctx, id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return fmt.Errorf("store: delete git connection: %w", ErrConnectionInUse)
		}
		return mapErr("delete git connection", err)
	}
	if n == 0 {
		return fmt.Errorf("store: delete git connection: %w", ErrNotFound)
	}
	return nil
}

// CreateRepositoryWithProject creates a repository under a connection and links
// it as the primary repository of a project (creating the project if needed).
func (s *Store) CreateRepositoryWithProject(ctx context.Context, in NewRepository) (RepositoryDetail, error) {
	var detail RepositoryDetail
	err := s.inTx(ctx, func(q *db.Queries) error {
		conn, err := q.GetGitConnection(ctx, in.ConnectionID)
		if err != nil {
			return mapErr("get git connection", err)
		}
		provider := domain.GitProviderKind(conn.Provider)
		fullName := strings.TrimSpace(in.FullName)
		if err := domain.ValidateRepoFullName(fullName); err != nil {
			return fmt.Errorf("store: create repository: %w", err)
		}
		baseBranch := strings.TrimSpace(in.BaseBranch)
		if baseBranch == "" {
			baseBranch = "main"
		}
		if err := domain.ValidateBaseBranch(baseBranch); err != nil {
			return fmt.Errorf("store: create repository: %w", err)
		}
		cloneURL := strings.TrimSpace(in.CloneURL)
		if cloneURL == "" {
			cloneURL = domain.DefaultCloneURL(conn.BaseUrl, fullName)
		}
		projectName := strings.TrimSpace(in.ProjectName)
		if projectName == "" {
			projectName = fullName
		}
		keyPrefix := strings.ToLower(strings.TrimSpace(in.ProjectKeyPrefix))

		proj, err := q.GetProjectByName(ctx, projectName)
		if errors.Is(err, pgx.ErrNoRows) {
			if keyPrefix == "" {
				return fmt.Errorf("store: create repository: project key_prefix is required")
			}
			proj, err = q.CreateProject(ctx, db.CreateProjectParams{
				ID:        domain.NewID(),
				Name:      projectName,
				KeyPrefix: keyPrefix,
			})
			if err != nil {
				return mapErr("create project", err)
			}
		} else if err != nil {
			return mapErr("get project by name", err)
		}

		repo, err := q.CreateRepository(ctx, db.CreateRepositoryParams{
			ID:           domain.NewID(),
			ConnectionID: conn.ID,
			FullName:     fullName,
			CloneUrl:     cloneURL,
			BaseBranch:   baseBranch,
		})
		if err != nil {
			return mapErr("create repository", err)
		}
		if err := appendRepository(ctx, q, proj.ID, repo.ID, fullName); err != nil {
			return err
		}
		linked, err := q.ListProjectRepositories(ctx, proj.ID)
		if err != nil {
			return mapErr("list project repositories", err)
		}
		primary := len(linked) == 1
		if !primary && strings.TrimSpace(in.By) != "" {
			if err := recordChange(ctx, q, proj.ID, SettingRepositoryLinked, "", fullName, in.By); err != nil {
				return err
			}
		}
		detail = RepositoryDetail{
			Repository:         repoFromDB(repo),
			ConnectionName:     conn.Name,
			ConnectionProvider: provider,
			Projects:           []RepositoryProject{{ID: proj.ID, Name: proj.Name, KeyPrefix: proj.KeyPrefix, Primary: primary, RepositoryCount: int64(len(linked))}},
		}
		return nil
	})
	return detail, err
}

// GetRepository loads a repository by ID.
func (s *Store) GetRepository(ctx context.Context, id uuid.UUID) (domain.Repository, error) {
	row, err := s.q.GetRepository(ctx, id)
	if err != nil {
		return domain.Repository{}, mapErr("get repository", err)
	}
	return repoFromDB(row), nil
}

// GetRepositoryByFullName looks up a repository case-insensitively by full name.
func (s *Store) GetRepositoryByFullName(ctx context.Context, fullName string) (domain.Repository, error) {
	row, err := s.q.GetRepositoryByFullName(ctx, strings.TrimSpace(fullName))
	if err != nil {
		return domain.Repository{}, mapErr("get repository by full name", err)
	}
	return repoFromDB(row), nil
}

// ListRepositories returns all repositories with their connection and the
// projects each is linked to.
func (s *Store) ListRepositories(ctx context.Context) ([]RepositoryDetail, error) {
	rows, err := s.q.ListRepositoriesWithDetails(ctx)
	if err != nil {
		return nil, mapErr("list repositories", err)
	}
	var out []RepositoryDetail
	for _, r := range rows {
		if n := len(out); n == 0 || out[n-1].ID != r.ID {
			out = append(out, RepositoryDetail{
				Repository: domain.Repository{
					ID:           r.ID,
					ConnectionID: r.ConnectionID,
					FullName:     r.FullName,
					CloneURL:     r.CloneUrl,
					BaseBranch:   r.BaseBranch,
					CreatedAt:    r.CreatedAt,
					UpdatedAt:    r.UpdatedAt,
				},
				ConnectionName:     r.ConnectionName,
				ConnectionProvider: domain.GitProviderKind(r.ConnectionProvider),
			})
		}
		if r.ProjectID == nil {
			continue
		}
		d := &out[len(out)-1]
		d.Projects = append(d.Projects, RepositoryProject{
			ID:              *r.ProjectID,
			Name:            deref(r.ProjectName),
			KeyPrefix:       deref(r.ProjectKeyPrefix),
			Primary:         r.ProjectPrimary != nil && *r.ProjectPrimary,
			IssueCount:      r.ProjectIssueCount,
			ReleaseCount:    r.ProjectReleaseCount,
			RepositoryCount: r.ProjectRepositoryCount,
		})
	}
	return out, nil
}

// UpdateRepository updates a repository's connection, clone URL, and base branch.
func (s *Store) UpdateRepository(ctx context.Context, in UpdateRepositoryParams) (RepositoryDetail, error) {
	var detail RepositoryDetail
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetRepository(ctx, in.ID)
		if err != nil {
			return mapErr("get repository", err)
		}
		connID := in.ConnectionID
		if connID == uuid.Nil {
			connID = cur.ConnectionID
		}
		conn, err := q.GetGitConnection(ctx, connID)
		if err != nil {
			return mapErr("get git connection", err)
		}
		baseBranch := cur.BaseBranch
		if b := strings.TrimSpace(in.BaseBranch); b != "" {
			if err := domain.ValidateBaseBranch(b); err != nil {
				return fmt.Errorf("store: update repository: %w", err)
			}
			baseBranch = b
		}
		cloneURL := strings.TrimSpace(in.CloneURL)
		if cloneURL == "" {
			cloneURL = cur.CloneUrl
		}
		updated, err := q.UpdateRepository(ctx, db.UpdateRepositoryParams{
			ID:           in.ID,
			ConnectionID: conn.ID,
			CloneUrl:     cloneURL,
			BaseBranch:   baseBranch,
		})
		if err != nil {
			return mapErr("update repository", err)
		}
		detail = RepositoryDetail{
			Repository:         repoFromDB(updated),
			ConnectionName:     conn.Name,
			ConnectionProvider: domain.GitProviderKind(conn.Provider),
		}
		projs, err := q.ListProjectsForRepository(ctx, updated.FullName)
		if err != nil {
			return mapErr("list repository projects", err)
		}
		for _, p := range projs {
			detail.Projects = append(detail.Projects, RepositoryProject{ID: p.ID, Name: p.Name, KeyPrefix: p.KeyPrefix})
		}
		return nil
	})
	return detail, err
}

// DeleteRepository removes a repository and unlinks it from projects. A
// project's primary repository stays while the project has others (unlink them
// first, ErrPrimaryRepository). Any
// project that has no remaining repositories, issues, or releases is cleaned up;
// projects with historical data remain intact.
func (s *Store) DeleteRepository(ctx context.Context, id uuid.UUID) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		projIDs, err := q.ListProjectIDsByRepository(ctx, id)
		if err != nil {
			return mapErr("list repository projects", err)
		}
		for _, pid := range projIDs {
			link, err := q.GetProjectRepositoryLink(ctx, db.GetProjectRepositoryLinkParams{ProjectID: pid, RepositoryID: id})
			if err != nil {
				return mapErr("get repository link", err)
			}
			n, err := q.CountProjectRepositories(ctx, pid)
			if err != nil {
				return mapErr("count project repositories", err)
			}
			if link.IsPrimary && n > 1 {
				return fmt.Errorf("store: delete repository: %w", ErrPrimaryRepository)
			}
		}
		if err := checkRepositoryFree(ctx, q, id, nil); err != nil {
			return fmt.Errorf("store: delete repository: %w", err)
		}
		if err := q.UnlinkRepository(ctx, id); err != nil {
			return mapErr("unlink repository", err)
		}
		n, err := q.DeleteRepository(ctx, id)
		if err != nil {
			return mapErr("delete repository", err)
		}
		if n == 0 {
			return fmt.Errorf("store: delete repository: %w", ErrNotFound)
		}
		for _, pid := range projIDs {
			remRepos, err := q.CountProjectRepositories(ctx, pid)
			if err != nil {
				return mapErr("count project repositories", err)
			}
			if remRepos > 0 {
				continue
			}
			issues, err := q.CountProjectIssues(ctx, pid)
			if err != nil {
				return mapErr("count project issues", err)
			}
			releases, err := q.CountProjectReleases(ctx, pid)
			if err != nil {
				return mapErr("count project releases", err)
			}
			if issues == 0 && releases == 0 {
				// Its recorded changes and members go with it: they cannot outlive it.
				if err := q.PurgeProjectSettingChanges(ctx, pid); err != nil {
					return mapErr("delete empty project changes", err)
				}
				if err := q.PurgeProjectMembers(ctx, pid); err != nil {
					return mapErr("delete empty project members", err)
				}
				if err := q.DeleteProject(ctx, pid); err != nil {
					return mapErr("delete empty project", err)
				}
			}
		}
		return nil
	})
}

// ListPrimaryProjectRepos returns the primary repository of every project that
// has one. A project's issues come from it and its .factory/ lives in it (D172),
// so intake and flag cleanup read these and no other linked repository.
func (s *Store) ListPrimaryProjectRepos(ctx context.Context) ([]ActiveProjectRepo, error) {
	rows, err := s.q.ListPrimaryProjectRepositories(ctx)
	if err != nil {
		return nil, mapErr("list primary project repositories", err)
	}
	out := make([]ActiveProjectRepo, len(rows))
	for i, r := range rows {
		out[i] = ActiveProjectRepo{
			ProjectID:        r.ProjectID,
			ProjectName:      r.ProjectName,
			ProjectKeyPrefix: r.ProjectKeyPrefix,
			RepositoryID:     r.RepositoryID,
			ConnectionID:     r.ConnectionID,
			FullName:         r.FullName,
			CloneURL:         r.CloneUrl,
			BaseBranch:       r.BaseBranch,
			Primary:          true,
			Provider:         domain.GitProviderKind(r.ConnectionProvider),
		}
	}
	return out, nil
}

// ListLinkedProjectRepos returns every repository linked to a project, the
// primary and the others, each project's in its declared order. A change
// request can open in any of them, so the preview checks read these (D172).
func (s *Store) ListLinkedProjectRepos(ctx context.Context) ([]ActiveProjectRepo, error) {
	rows, err := s.q.ListLinkedProjectRepositories(ctx)
	if err != nil {
		return nil, mapErr("list linked project repositories", err)
	}
	out := make([]ActiveProjectRepo, len(rows))
	for i, r := range rows {
		out[i] = ActiveProjectRepo{
			ProjectID:        r.ProjectID,
			ProjectName:      r.ProjectName,
			ProjectKeyPrefix: r.ProjectKeyPrefix,
			RepositoryID:     r.RepositoryID,
			ConnectionID:     r.ConnectionID,
			FullName:         r.FullName,
			CloneURL:         r.CloneUrl,
			BaseBranch:       r.BaseBranch,
			Primary:          r.IsPrimary,
			Position:         int(r.Position),
			Provider:         domain.GitProviderKind(r.ConnectionProvider),
		}
	}
	return out, nil
}

// GetPrimaryRepoForProject returns the primary repository for a project.
func (s *Store) GetPrimaryRepoForProject(ctx context.Context, projectID uuid.UUID) (ActiveProjectRepo, error) {
	proj, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return ActiveProjectRepo{}, mapErr("get project", err)
	}
	row, err := s.q.GetPrimaryRepositoryForProject(ctx, projectID)
	if err != nil {
		return ActiveProjectRepo{}, mapErr("get primary repository", err)
	}
	return ActiveProjectRepo{
		ProjectID:        proj.ID,
		ProjectName:      proj.Name,
		ProjectKeyPrefix: proj.KeyPrefix,
		RepositoryID:     row.ID,
		ConnectionID:     row.ConnectionID,
		FullName:         row.FullName,
		CloneURL:         row.CloneUrl,
		BaseBranch:       row.BaseBranch,
		Primary:          true,
		Provider:         domain.GitProviderKind(row.ConnectionProvider),
	}, nil
}

// SeedHelmReposOnce imports legacy Helm-configured GitHub repositories into
// Postgres once per database, guarded by bootstrap_markers("helm_repos").
// Subsequent restarts never re-create repositories removed or edited in the UI.
func (s *Store) SeedHelmReposOnce(ctx context.Context, connIn NewGitConnection, repos []HelmRepoSeed) (bool, error) {
	if len(repos) == 0 {
		return false, nil
	}
	var seeded bool
	err := s.inTx(ctx, func(q *db.Queries) error {
		applied, err := q.HasBootstrapMarker(ctx, helmReposBootstrapKey)
		if err != nil {
			return mapErr("check helm bootstrap marker", err)
		}
		if applied {
			return nil
		}

		baseURL, err := resolveBaseURL(connIn.Provider, connIn.BaseURL)
		if err != nil {
			return fmt.Errorf("store: seed helm repos: %w", err)
		}
		apiURL, err := resolveAPIURL(connIn.APIURL)
		if err != nil {
			return fmt.Errorf("store: seed helm repos: api_url: %w", err)
		}
		connName := strings.TrimSpace(connIn.Name)
		if connName == "" {
			connName = "GitHub (migrated from Helm)"
		}
		conn, err := q.GetGitConnectionByName(ctx, connName)
		if errors.Is(err, pgx.ErrNoRows) {
			conn, err = q.CreateGitConnection(ctx, db.CreateGitConnectionParams{
				ID:                  domain.NewID(),
				Name:                connName,
				Provider:            string(connIn.Provider),
				AuthType:            string(connIn.AuthType),
				BaseUrl:             baseURL,
				ApiUrl:              apiURL,
				AppID:               connIn.AppID,
				InstallationID:      connIn.InstallationID,
				Username:            strings.TrimSpace(connIn.Username),
				EncryptedCredential: connIn.EncryptedCredential,
				CredentialHint:      connIn.CredentialHint,
				CreatedBy:           connIn.CreatedBy,
			})
			if err != nil {
				return mapErr("seed git connection", err)
			}
		} else if err != nil {
			return mapErr("lookup seed git connection", err)
		}

		for _, r := range repos {
			fullName := strings.TrimSpace(r.FullName)
			if err := domain.ValidateRepoFullName(fullName); err != nil {
				return fmt.Errorf("store: seed repo %q: %w", r.FullName, err)
			}
			baseBranch := strings.TrimSpace(r.BaseBranch)
			if baseBranch == "" {
				baseBranch = "main"
			}
			if err := domain.ValidateBaseBranch(baseBranch); err != nil {
				return fmt.Errorf("store: seed repo %q: %w", r.FullName, err)
			}
			cloneURL := strings.TrimSpace(r.CloneURL)
			if cloneURL == "" {
				cloneURL = domain.DefaultCloneURL(conn.BaseUrl, fullName)
			}

			proj, err := q.GetProjectByName(ctx, fullName)
			if errors.Is(err, pgx.ErrNoRows) {
				proj, err = q.CreateProject(ctx, db.CreateProjectParams{
					ID:        domain.NewID(),
					Name:      fullName,
					KeyPrefix: strings.ToLower(strings.TrimSpace(r.KeyPrefix)),
				})
				if err != nil {
					return mapErr("seed project", err)
				}
			} else if err != nil {
				return mapErr("lookup seed project", err)
			}

			repo, err := q.GetRepositoryByFullName(ctx, fullName)
			if errors.Is(err, pgx.ErrNoRows) {
				repo, err = q.CreateRepository(ctx, db.CreateRepositoryParams{
					ID:           domain.NewID(),
					ConnectionID: conn.ID,
					FullName:     fullName,
					CloneUrl:     cloneURL,
					BaseBranch:   baseBranch,
				})
				if err != nil {
					return mapErr("seed repository", err)
				}
			} else if err != nil {
				return mapErr("lookup seed repository", err)
			}

			if err := q.LinkProjectRepository(ctx, db.LinkProjectRepositoryParams{
				ProjectID:    proj.ID,
				RepositoryID: repo.ID,
				IsPrimary:    true,
			}); err != nil {
				return mapErr("link seeded repository", err)
			}
		}

		if err := q.MarkBootstrapApplied(ctx, helmReposBootstrapKey); err != nil {
			return mapErr("mark helm bootstrap applied", err)
		}
		seeded = true
		return nil
	})
	return seeded, err
}

func connectionFromDB(r db.GitConnection, repoCount int) GitConnectionRecord {
	return GitConnectionRecord{
		GitConnection: domain.GitConnection{
			ID:             r.ID,
			Name:           r.Name,
			Provider:       domain.GitProviderKind(r.Provider),
			AuthType:       domain.ConnectionAuthType(r.AuthType),
			BaseURL:        r.BaseUrl,
			APIURL:         r.ApiUrl,
			AppID:          r.AppID,
			InstallationID: r.InstallationID,
			Username:       r.Username,
			CredentialHint: r.CredentialHint,
			CreatedBy:      r.CreatedBy,
			CreatedAt:      r.CreatedAt,
			UpdatedAt:      r.UpdatedAt,
		},
		RepositoryCount:        repoCount,
		EncryptedCredential:    r.EncryptedCredential,
		EncryptedWebhookSecret: r.WebhookSecretCiphertext,
	}
}

func repoFromDB(r db.Repository) domain.Repository {
	return domain.Repository{
		ID:           r.ID,
		ConnectionID: r.ConnectionID,
		FullName:     r.FullName,
		CloneURL:     r.CloneUrl,
		BaseBranch:   r.BaseBranch,
		CreatedAt:    r.CreatedAt,
		UpdatedAt:    r.UpdatedAt,
	}
}
