package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

var (
	// ErrTrackerConnectionInUse is returned when deleting a tracker connection
	// a project still names.
	ErrTrackerConnectionInUse = errors.New("store: tracker connection is used by a project")
	// ErrTrackerScopeTaken is returned when another project already takes issues
	// from the connection and scope (D231 (4)).
	ErrTrackerScopeTaken = errors.New("store: another project uses that tracker scope")
	// ErrTrackerSwitchWithIssues is returned when a project that has issues would
	// move to or from an issue tracker with its own keys (D231): its issues keep
	// keys the other numbering would reuse.
	ErrTrackerSwitchWithIssues = errors.New("store: the project has issues and its tracker would change")
)

// SettingTracker names the project tracker setting in a change record.
const SettingTracker = "tracker"

// TrackerConnectionRecord is a tracker connection as stored: its secrets stay
// sealed (D148) and handlers must never serialize the Sealed fields.
type TrackerConnectionRecord struct {
	ID       uuid.UUID
	Name     string
	Kind     string
	BaseURL  string
	AuthType string
	Username string
	// SealedCredential is the API token or key, or the OAuth access token;
	// empty on an OAuth connection nobody has authorized yet.
	SealedCredential    []byte
	SealedRefreshToken  []byte
	TokenExpiresAt      *time.Time
	CloudID             string
	CredentialHint      string
	ActsAs              string
	NeedsReauth         bool
	SealedWebhookSecret []byte
	WebhookExpiresAt    *time.Time
	WebhookError        string
	CreatedBy           string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	// ProjectCount is how many projects name the connection (listings only).
	ProjectCount int
}

// Authorized reports whether the connection holds a credential.
func (r TrackerConnectionRecord) Authorized() bool { return len(r.SealedCredential) > 0 }

// NewTrackerConnection is the input to CreateTrackerConnection. An OAuth
// connection is created without a credential and filled when authorized.
type NewTrackerConnection struct {
	Name             string
	Kind             string
	BaseURL          string
	AuthType         string
	Username         string
	SealedCredential []byte
	CredentialHint   string
	CreatedBy        string
}

// TrackerTokens is an OAuth grant or refresh to store. Empty BaseURL, CloudID
// and ActsAs keep what the connection has.
type TrackerTokens struct {
	ID                 uuid.UUID
	SealedAccess       []byte
	SealedRefreshToken []byte
	ExpiresAt          *time.Time
	Hint               string
	BaseURL            string
	CloudID            string
	ActsAs             string
}

// TrackerOAuthApp is the OAuth app registered for a tracker kind.
type TrackerOAuthApp struct {
	Kind               string
	ClientID           string
	SealedClientSecret []byte
	CreatedBy          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// TrackerOAuthState is a started authorization.
type TrackerOAuthState struct {
	State        string
	UserID       uuid.UUID
	ConnectionID uuid.UUID
	ExpiresAt    time.Time
}

// ProjectTracker is a project's tracker setting. A nil ConnectionID means the
// project's primary repository's git host (D213 (1)).
type ProjectTracker struct {
	ConnectionID *uuid.UUID
	Scope        string
	Filter       string
	// Statuses are the status names the project's config gives the tracker to
	// write, keyed start, complete and cancel (D233); read from the config by
	// intake, never set through SetProjectTracker.
	Statuses map[string]string
}

func trackerConnectionFromDB(r db.TrackerConnection) TrackerConnectionRecord {
	return TrackerConnectionRecord{ID: r.ID, Name: r.Name, Kind: r.Kind, BaseURL: r.BaseUrl, AuthType: r.AuthType, Username: r.Username,
		SealedCredential: r.CredentialCiphertext, SealedRefreshToken: r.RefreshTokenCiphertext, TokenExpiresAt: r.TokenExpiresAt,
		CloudID: r.CloudID, CredentialHint: r.CredentialHint, ActsAs: r.ActsAs, NeedsReauth: r.NeedsReauth,
		SealedWebhookSecret: r.WebhookSecretCiphertext, WebhookExpiresAt: r.WebhookExpiresAt, WebhookError: r.WebhookError,
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func trackerOAuthAppFromDB(r db.TrackerOauthApp) TrackerOAuthApp {
	return TrackerOAuthApp{Kind: r.Kind, ClientID: r.ClientID, SealedClientSecret: r.ClientSecretCiphertext,
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// CreateTrackerConnection adds a tracker connection. A name another has fails
// with ErrConflict.
func (s *Store) CreateTrackerConnection(ctx context.Context, in NewTrackerConnection) (TrackerConnectionRecord, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return TrackerConnectionRecord{}, errors.New("store: create tracker connection: name is required")
	}
	row, err := s.q.CreateTrackerConnection(ctx, db.CreateTrackerConnectionParams{ID: domain.NewID(), Name: name, Kind: in.Kind,
		BaseUrl: in.BaseURL, AuthType: in.AuthType, Username: in.Username, CredentialCiphertext: nonNil(in.SealedCredential),
		CredentialHint: in.CredentialHint, CreatedBy: in.CreatedBy})
	if err != nil {
		return TrackerConnectionRecord{}, mapErr("create tracker connection", err)
	}
	return trackerConnectionFromDB(row), nil
}

// GetTrackerConnection loads a tracker connection by id.
func (s *Store) GetTrackerConnection(ctx context.Context, id uuid.UUID) (TrackerConnectionRecord, error) {
	row, err := s.q.GetTrackerConnection(ctx, id)
	if err != nil {
		return TrackerConnectionRecord{}, mapErr("get tracker connection", err)
	}
	n, err := s.q.CountProjectsOfTrackerConnection(ctx, &id)
	if err != nil {
		return TrackerConnectionRecord{}, mapErr("count tracker connection projects", err)
	}
	out := trackerConnectionFromDB(row)
	out.ProjectCount = int(n)
	return out, nil
}

// ListTrackerConnections lists every tracker connection, oldest first.
func (s *Store) ListTrackerConnections(ctx context.Context) ([]TrackerConnectionRecord, error) {
	rows, err := s.q.ListTrackerConnections(ctx)
	if err != nil {
		return nil, mapErr("list tracker connections", err)
	}
	out := make([]TrackerConnectionRecord, len(rows))
	for i, r := range rows {
		out[i] = trackerConnectionFromDB(db.TrackerConnection{ID: r.ID, Name: r.Name, Kind: r.Kind, BaseUrl: r.BaseUrl, AuthType: r.AuthType,
			Username: r.Username, CredentialCiphertext: r.CredentialCiphertext, RefreshTokenCiphertext: r.RefreshTokenCiphertext,
			TokenExpiresAt: r.TokenExpiresAt, CloudID: r.CloudID, CredentialHint: r.CredentialHint, ActsAs: r.ActsAs,
			NeedsReauth: r.NeedsReauth, WebhookSecretCiphertext: r.WebhookSecretCiphertext, WebhookExpiresAt: r.WebhookExpiresAt,
			WebhookError: r.WebhookError, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
		out[i].ProjectCount = int(r.ProjectCount)
	}
	return out, nil
}

// UpdateTrackerConnection changes a connection's name, Jira site and account
// email. Kind and auth type are fixed. A name another has fails with ErrConflict.
func (s *Store) UpdateTrackerConnection(ctx context.Context, id uuid.UUID, name, baseURL, username string) (TrackerConnectionRecord, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return TrackerConnectionRecord{}, errors.New("store: update tracker connection: name is required")
	}
	row, err := s.q.UpdateTrackerConnection(ctx, db.UpdateTrackerConnectionParams{ID: id, Name: name, BaseUrl: baseURL, Username: username})
	if err != nil {
		return TrackerConnectionRecord{}, mapErr("update tracker connection", err)
	}
	return trackerConnectionFromDB(row), nil
}

// SetTrackerCredential replaces the API token or key of a token connection.
func (s *Store) SetTrackerCredential(ctx context.Context, id uuid.UUID, sealed []byte, hint string) (TrackerConnectionRecord, error) {
	row, err := s.q.SetTrackerConnectionCredential(ctx, db.SetTrackerConnectionCredentialParams{ID: id, CredentialCiphertext: nonNil(sealed), CredentialHint: hint})
	if err != nil {
		return TrackerConnectionRecord{}, mapErr("set tracker credential", err)
	}
	return trackerConnectionFromDB(row), nil
}

// SetTrackerTokens stores an OAuth grant or refresh and clears the
// reauthorization flag.
func (s *Store) SetTrackerTokens(ctx context.Context, in TrackerTokens) (TrackerConnectionRecord, error) {
	return setTrackerTokens(ctx, s.q, in)
}

func setTrackerTokens(ctx context.Context, q *db.Queries, in TrackerTokens) (TrackerConnectionRecord, error) {
	row, err := q.SetTrackerConnectionTokens(ctx, db.SetTrackerConnectionTokensParams{ID: in.ID, CredentialCiphertext: nonNil(in.SealedAccess),
		RefreshTokenCiphertext: in.SealedRefreshToken, TokenExpiresAt: in.ExpiresAt, CredentialHint: in.Hint,
		BaseUrl: in.BaseURL, CloudID: in.CloudID, ActsAs: in.ActsAs})
	if err != nil {
		return TrackerConnectionRecord{}, mapErr("set tracker tokens", err)
	}
	return trackerConnectionFromDB(row), nil
}

// RefreshTrackerTokens runs fn on the connection with its row locked, so two
// refreshes of a rotating refresh token cannot race (Atlassian invalidates the
// old one). fn returns the tokens to store, or nil when the connection no
// longer needs them; an error rolls back and is returned.
func (s *Store) RefreshTrackerTokens(ctx context.Context, id uuid.UUID, fn func(cur TrackerConnectionRecord) (*TrackerTokens, error)) (TrackerConnectionRecord, error) {
	var out TrackerConnectionRecord
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.LockTrackerConnection(ctx, id)
		if err != nil {
			return mapErr("lock tracker connection", err)
		}
		out = trackerConnectionFromDB(row)
		tok, err := fn(out)
		if err != nil || tok == nil {
			return err
		}
		tok.ID = id
		out, err = setTrackerTokens(ctx, q, *tok)
		return err
	})
	return out, err
}

// SetTrackerActsAs records who a connection's credential acts as.
func (s *Store) SetTrackerActsAs(ctx context.Context, id uuid.UUID, actsAs string) error {
	return mapErr("set tracker acts as", s.q.SetTrackerConnectionActsAs(ctx, db.SetTrackerConnectionActsAsParams{ID: id, ActsAs: actsAs}))
}

// SetTrackerNeedsReauth flags a connection whose grant a person must renew, or
// clears the flag.
func (s *Store) SetTrackerNeedsReauth(ctx context.Context, id uuid.UUID, needs bool) error {
	return mapErr("set tracker needs reauth", s.q.SetTrackerConnectionNeedsReauth(ctx, db.SetTrackerConnectionNeedsReauthParams{ID: id, NeedsReauth: needs}))
}

// DeleteTrackerConnection removes a connection no project names.
func (s *Store) DeleteTrackerConnection(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteTrackerConnection(ctx, id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return fmt.Errorf("store: delete tracker connection: %w", ErrTrackerConnectionInUse)
		}
		return mapErr("delete tracker connection", err)
	}
	if n == 0 {
		return fmt.Errorf("store: delete tracker connection: %w", ErrNotFound)
	}
	return nil
}

// UpsertTrackerOAuthApp registers or replaces a kind's OAuth app.
func (s *Store) UpsertTrackerOAuthApp(ctx context.Context, kind, clientID string, sealedSecret []byte, by string) (TrackerOAuthApp, error) {
	row, err := s.q.UpsertTrackerOAuthApp(ctx, db.UpsertTrackerOAuthAppParams{Kind: kind, ClientID: clientID, ClientSecretCiphertext: sealedSecret, CreatedBy: by})
	if err != nil {
		return TrackerOAuthApp{}, mapErr("upsert tracker oauth app", err)
	}
	return trackerOAuthAppFromDB(row), nil
}

// GetTrackerOAuthApp loads a kind's OAuth app; ErrNotFound when none is registered.
func (s *Store) GetTrackerOAuthApp(ctx context.Context, kind string) (TrackerOAuthApp, error) {
	row, err := s.q.GetTrackerOAuthApp(ctx, kind)
	if err != nil {
		return TrackerOAuthApp{}, mapErr("get tracker oauth app", err)
	}
	return trackerOAuthAppFromDB(row), nil
}

// ListTrackerOAuthApps lists the registered OAuth apps by kind.
func (s *Store) ListTrackerOAuthApps(ctx context.Context) ([]TrackerOAuthApp, error) {
	rows, err := s.q.ListTrackerOAuthApps(ctx)
	if err != nil {
		return nil, mapErr("list tracker oauth apps", err)
	}
	out := make([]TrackerOAuthApp, len(rows))
	for i, r := range rows {
		out[i] = trackerOAuthAppFromDB(r)
	}
	return out, nil
}

// DeleteTrackerOAuthApp removes a kind's OAuth app.
func (s *Store) DeleteTrackerOAuthApp(ctx context.Context, kind string) error {
	n, err := s.q.DeleteTrackerOAuthApp(ctx, kind)
	if err != nil {
		return mapErr("delete tracker oauth app", err)
	}
	if n == 0 {
		return fmt.Errorf("store: delete tracker oauth app: %w", ErrNotFound)
	}
	return nil
}

// CreateTrackerOAuthState records a started authorization and drops the ones
// that expired before now.
func (s *Store) CreateTrackerOAuthState(ctx context.Context, in TrackerOAuthState, now time.Time) error {
	if _, err := s.q.DeleteExpiredTrackerOAuthStates(ctx, now); err != nil {
		return mapErr("prune tracker oauth states", err)
	}
	return mapErr("create tracker oauth state", s.q.CreateTrackerOAuthState(ctx, db.CreateTrackerOAuthStateParams{State: in.State,
		UserID: in.UserID, ConnectionID: in.ConnectionID, ExpiresAt: in.ExpiresAt}))
}

// ConsumeTrackerOAuthState reads and deletes a state; a state that is unknown,
// used or expired at now is ErrNotFound.
func (s *Store) ConsumeTrackerOAuthState(ctx context.Context, state string, now time.Time) (TrackerOAuthState, error) {
	row, err := s.q.ConsumeTrackerOAuthState(ctx, db.ConsumeTrackerOAuthStateParams{State: state, Now: now})
	if err != nil {
		return TrackerOAuthState{}, mapErr("consume tracker oauth state", err)
	}
	return TrackerOAuthState{State: row.State, UserID: row.UserID, ConnectionID: row.ConnectionID, ExpiresAt: row.ExpiresAt}, nil
}

// GetProjectTracker reads a project's tracker setting.
func (s *Store) GetProjectTracker(ctx context.Context, projectID uuid.UUID) (ProjectTracker, error) {
	row, err := s.q.GetProjectTracker(ctx, projectID)
	if err != nil {
		return ProjectTracker{}, mapErr("get project tracker", err)
	}
	var statuses map[string]string
	if len(row.TrackerStatuses) > 0 {
		if err := json.Unmarshal(row.TrackerStatuses, &statuses); err != nil {
			return ProjectTracker{}, fmt.Errorf("store: project tracker statuses: %w", err)
		}
	}
	return ProjectTracker{ConnectionID: row.TrackerConnectionID, Scope: row.TrackerScope, Filter: row.TrackerFilter, Statuses: statuses}, nil
}

// SetProjectTrackerStatuses keeps the status names a project's config gives
// its tracker (D233); nil or empty clears them.
func (s *Store) SetProjectTrackerStatuses(ctx context.Context, projectID uuid.UUID, statuses map[string]string) error {
	raw, err := json.Marshal(statuses)
	if err != nil {
		return fmt.Errorf("store: tracker statuses: %w", err)
	}
	if len(statuses) == 0 {
		raw = []byte("{}")
	}
	return mapErr("set project tracker statuses", s.q.SetProjectTrackerStatuses(ctx, db.SetProjectTrackerStatusesParams{ID: projectID, TrackerStatuses: raw}))
}

// ListProjectsOfTrackerConnection lists the projects that name a connection.
func (s *Store) ListProjectsOfTrackerConnection(ctx context.Context, id uuid.UUID) ([]domain.Project, error) {
	rows, err := s.q.ListProjectsOfTrackerConnection(ctx, &id)
	if err != nil {
		return nil, mapErr("list tracker connection projects", err)
	}
	out := make([]domain.Project, len(rows))
	for i, r := range rows {
		out[i] = projectFromRow(r)
	}
	return out, nil
}

// SetProjectTracker saves a project's tracker and records who changed it. A
// connection and scope belong to one project at most (ErrTrackerScopeTaken),
// and a project that has issues cannot move to or from a tracker connection or
// to another scope (ErrTrackerSwitchWithIssues): Jira and Linear issues keep the
// tracker's numbers as keys (D231), which another numbering would reuse. A
// change of the filter alone is allowed. It returns the setting as saved.
func (s *Store) SetProjectTracker(ctx context.Context, projectID uuid.UUID, in ProjectTracker, by string) (ProjectTracker, error) {
	if strings.TrimSpace(by) == "" {
		return ProjectTracker{}, errors.New("store: set project tracker: empty actor")
	}
	if in.ConnectionID == nil && (in.Scope != "" || in.Filter != "") {
		return ProjectTracker{}, errors.New("store: set project tracker: a scope or filter needs a tracker connection")
	}
	var saved ProjectTracker
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProjectRow(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		cur, err := q.GetProjectTracker(ctx, projectID)
		if err != nil {
			return mapErr("get project tracker", err)
		}
		old := ProjectTracker{ConnectionID: cur.TrackerConnectionID, Scope: cur.TrackerScope, Filter: cur.TrackerFilter}
		saved = old
		if sameTrackerScope(old, in) && old.Filter == in.Filter {
			return nil
		}
		if !sameTrackerScope(old, in) {
			n, err := q.CountProjectIssues(ctx, projectID)
			if err != nil {
				return mapErr("count project issues", err)
			}
			if n > 0 {
				return fmt.Errorf("store: set project tracker: %w", ErrTrackerSwitchWithIssues)
			}
		}
		if in.ConnectionID != nil {
			if _, err := q.GetTrackerConnection(ctx, *in.ConnectionID); err != nil {
				return mapErr("get tracker connection", err)
			}
			others, err := q.ListOtherProjectsUsingTrackerScope(ctx, db.ListOtherProjectsUsingTrackerScopeParams{ConnectionID: in.ConnectionID, Scope: in.Scope, ExceptID: projectID})
			if err != nil {
				return mapErr("list projects using tracker scope", err)
			}
			if len(others) > 0 {
				return fmt.Errorf("store: set project tracker: %w by %s", ErrTrackerScopeTaken, others[0].Name)
			}
		}
		if err := q.SetProjectTracker(ctx, db.SetProjectTrackerParams{ID: projectID, TrackerConnectionID: in.ConnectionID, TrackerScope: in.Scope, TrackerFilter: in.Filter}); err != nil {
			if errors.Is(mapErr("set project tracker", err), ErrConflict) {
				return fmt.Errorf("store: set project tracker: %w", ErrTrackerScopeTaken)
			}
			return mapErr("set project tracker", err)
		}
		saved = in
		_, err = q.CreateProjectSettingChange(ctx, db.CreateProjectSettingChangeParams{ID: domain.NewID(), ProjectID: projectID, Setting: SettingTracker,
			OldValue: trackerSettingText(old), NewValue: trackerSettingText(in), ChangedBy: by})
		return mapErr("record setting change", err)
	})
	return saved, err
}

func sameTrackerScope(a, b ProjectTracker) bool {
	if a.ConnectionID == nil || b.ConnectionID == nil {
		return a.ConnectionID == nil && b.ConnectionID == nil
	}
	return *a.ConnectionID == *b.ConnectionID && a.Scope == b.Scope
}

// trackerSettingText is a project's tracker as a change record shows it.
func trackerSettingText(t ProjectTracker) string {
	if t.ConnectionID == nil {
		return "primary repository's host"
	}
	text := t.ConnectionID.String() + " " + t.Scope
	if t.Filter != "" {
		text += " filter: " + t.Filter
	}
	return text
}

// CountProjectIssues counts a project's issues, of any status.
func (s *Store) CountProjectIssues(ctx context.Context, projectID uuid.UUID) (int64, error) {
	n, err := s.q.CountProjectIssues(ctx, projectID)
	return n, mapErr("count project issues", err)
}
