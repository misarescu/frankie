package store

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func mustTracker(t *testing.T, s *Store, name, kind string) TrackerConnectionRecord {
	t.Helper()
	auth := "token"
	rec, err := s.CreateTrackerConnection(t.Context(), NewTrackerConnection{Name: name, Kind: kind, AuthType: auth,
		SealedCredential: []byte("sealed-" + name), CredentialHint: "••••abcd", CreatedBy: "mihai"})
	if err != nil {
		t.Fatalf("CreateTrackerConnection: %v", err)
	}
	return rec
}

func TestTrackerConnectionCRUD(t *testing.T) { // M19, D213
	ctx := t.Context()
	s := newTestStore(t)

	lin := mustTracker(t, s, "linear-main", "linear")
	if lin.Kind != "linear" || lin.NeedsReauth || !lin.Authorized() || !bytes.Equal(lin.SealedCredential, []byte("sealed-linear-main")) {
		t.Fatalf("created = %+v", lin)
	}
	jira, err := s.CreateTrackerConnection(ctx, NewTrackerConnection{Name: "jira-fs", Kind: "jira", BaseURL: "https://fs.atlassian.net", AuthType: "oauth", CreatedBy: "mihai"})
	if err != nil {
		t.Fatal(err)
	}
	if jira.Authorized() {
		t.Error("an OAuth connection nobody authorized holds a credential")
	}
	if _, err := s.CreateTrackerConnection(ctx, NewTrackerConnection{Name: "jira-fs", Kind: "jira", AuthType: "token"}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate name err = %v, want ErrConflict", err)
	}
	if _, err := s.CreateTrackerConnection(ctx, NewTrackerConnection{Name: "gh", Kind: "github", AuthType: "token"}); err == nil {
		t.Error("an unknown kind was stored")
	}
	if _, err := s.CreateTrackerConnection(ctx, NewTrackerConnection{Name: "x", Kind: "jira", AuthType: "basic"}); err == nil {
		t.Error("an unknown auth type was stored")
	}

	list, err := s.ListTrackerConnections(ctx)
	if err != nil || len(list) != 2 || list[0].ID != lin.ID || list[1].ID != jira.ID {
		t.Fatalf("list = %+v, %v (want oldest first)", list, err)
	}

	up, err := s.UpdateTrackerConnection(ctx, jira.ID, "jira-main", "https://fs2.atlassian.net", "bot@example.com")
	if err != nil || up.Name != "jira-main" || up.BaseURL != "https://fs2.atlassian.net" || up.Username != "bot@example.com" || up.Kind != "jira" {
		t.Fatalf("updated = %+v, %v", up, err)
	}
	if _, err := s.UpdateTrackerConnection(ctx, jira.ID, "linear-main", "", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("rename onto another's name err = %v, want ErrConflict", err)
	}

	cred, err := s.SetTrackerCredential(ctx, lin.ID, []byte("sealed-new"), "••••wxyz")
	if err != nil || !bytes.Equal(cred.SealedCredential, []byte("sealed-new")) || cred.CredentialHint != "••••wxyz" {
		t.Fatalf("credential = %+v, %v", cred, err)
	}

	if err := s.SetTrackerNeedsReauth(ctx, lin.ID, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTrackerConnection(ctx, lin.ID)
	if err != nil || !got.NeedsReauth {
		t.Fatalf("get = %+v, %v; want needs reauth", got, err)
	}
	if err := s.SetTrackerActsAs(ctx, lin.ID, "Frankie (app)"); err != nil {
		t.Fatal(err)
	}
	cred, _ = s.SetTrackerCredential(ctx, lin.ID, []byte("sealed-newer"), "••••1111")
	if cred.NeedsReauth || cred.ActsAs != "Frankie (app)" {
		t.Errorf("a new credential keeps the flag: %+v", cred)
	}

	if err := s.DeleteTrackerConnection(ctx, lin.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTrackerConnection(ctx, lin.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetTrackerConnection(ctx, lin.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete err = %v, want ErrNotFound", err)
	}
}

func TestTrackerTokensAndRefresh(t *testing.T) { // M19, D232
	ctx := t.Context()
	s := newTestStore(t)
	c, err := s.CreateTrackerConnection(ctx, NewTrackerConnection{Name: "jira", Kind: "jira", AuthType: "oauth", CreatedBy: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	got, err := s.SetTrackerTokens(ctx, TrackerTokens{ID: c.ID, SealedAccess: []byte("a1"), SealedRefreshToken: []byte("r1"), ExpiresAt: &exp,
		Hint: "••••a1", BaseURL: "https://fs.atlassian.net", CloudID: "cloud-1", ActsAs: "bot"})
	if err != nil || got.CloudID != "cloud-1" || got.BaseURL != "https://fs.atlassian.net" || got.ActsAs != "bot" || got.TokenExpiresAt == nil || !got.TokenExpiresAt.Equal(exp) {
		t.Fatalf("tokens = %+v, %v", got, err)
	}

	// A refresh without the site keeps what the grant learned.
	exp2 := exp.Add(time.Hour)
	_ = s.SetTrackerNeedsReauth(ctx, c.ID, true)
	got, err = s.RefreshTrackerTokens(ctx, c.ID, func(cur TrackerConnectionRecord) (*TrackerTokens, error) {
		if !bytes.Equal(cur.SealedRefreshToken, []byte("r1")) {
			t.Errorf("fn saw refresh token %q", cur.SealedRefreshToken)
		}
		return &TrackerTokens{SealedAccess: []byte("a2"), SealedRefreshToken: []byte("r2"), ExpiresAt: &exp2, Hint: "••••a2"}, nil
	})
	if err != nil || !bytes.Equal(got.SealedCredential, []byte("a2")) || got.CloudID != "cloud-1" || got.NeedsReauth {
		t.Fatalf("refreshed = %+v, %v", got, err)
	}

	// An error rolls back; nil tokens change nothing.
	boom := errors.New("refused")
	if _, err := s.RefreshTrackerTokens(ctx, c.ID, func(TrackerConnectionRecord) (*TrackerTokens, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the fn's", err)
	}
	if _, err := s.RefreshTrackerTokens(ctx, c.ID, func(TrackerConnectionRecord) (*TrackerTokens, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.GetTrackerConnection(ctx, c.ID)
	if !bytes.Equal(cur.SealedCredential, []byte("a2")) {
		t.Errorf("credential = %q after a failed and an empty refresh", cur.SealedCredential)
	}
	if _, err := s.RefreshTrackerTokens(ctx, uuid.New(), func(TrackerConnectionRecord) (*TrackerTokens, error) { return nil, nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown connection err = %v, want ErrNotFound", err)
	}
}

func TestTrackerOAuthApps(t *testing.T) { // M19, D232
	ctx := t.Context()
	s := newTestStore(t)
	if _, err := s.GetTrackerOAuthApp(ctx, "linear"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, err := s.UpsertTrackerOAuthApp(ctx, "github", "id", []byte("s"), "ana"); err == nil {
		t.Fatal("an app for an unknown kind was stored")
	}
	if _, err := s.UpsertTrackerOAuthApp(ctx, "linear", "id-1", []byte("s1"), "ana"); err != nil {
		t.Fatal(err)
	}
	app, err := s.UpsertTrackerOAuthApp(ctx, "linear", "id-2", []byte("s2"), "bo")
	if err != nil || app.ClientID != "id-2" || !bytes.Equal(app.SealedClientSecret, []byte("s2")) || app.CreatedBy != "ana" {
		t.Fatalf("replaced = %+v, %v", app, err)
	}
	if _, err := s.UpsertTrackerOAuthApp(ctx, "jira", "j", []byte("sj"), "ana"); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListTrackerOAuthApps(ctx)
	if err != nil || len(list) != 2 || list[0].Kind != "jira" || list[1].Kind != "linear" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := s.DeleteTrackerOAuthApp(ctx, "linear"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTrackerOAuthApp(ctx, "linear"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete err = %v, want ErrNotFound", err)
	}
}

func TestTrackerOAuthState(t *testing.T) { // M19, D232: used once, ten minutes
	ctx := t.Context()
	s := newTestStore(t)
	c := mustTracker(t, s, "lin", "linear")
	user := uuid.New()
	if err := s.CreateTrackerOAuthState(ctx, TrackerOAuthState{State: "live", UserID: user, ConnectionID: c.ID, ExpiresAt: time.Now().Add(10 * time.Minute)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTrackerOAuthState(ctx, TrackerOAuthState{State: "stale", UserID: user, ConnectionID: c.ID, ExpiresAt: time.Now().Add(-time.Minute)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeTrackerOAuthState(ctx, "stale", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired state err = %v, want ErrNotFound", err)
	}
	got, err := s.ConsumeTrackerOAuthState(ctx, "live", time.Now())
	if err != nil || got.UserID != user || got.ConnectionID != c.ID {
		t.Fatalf("consumed = %+v, %v", got, err)
	}
	if _, err := s.ConsumeTrackerOAuthState(ctx, "live", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("second use err = %v, want ErrNotFound", err)
	}
	// Deleting the connection drops its pending states.
	_ = s.CreateTrackerOAuthState(ctx, TrackerOAuthState{State: "pending", UserID: user, ConnectionID: c.ID, ExpiresAt: time.Now().Add(time.Minute)}, time.Now())
	if err := s.DeleteTrackerConnection(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeTrackerOAuthState(ctx, "pending", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("state of a deleted connection err = %v, want ErrNotFound", err)
	}
}

func TestSetProjectTracker(t *testing.T) { // M19, D213 (1), D231 (4)
	ctx := t.Context()
	s := newTestStore(t)
	lin := mustTracker(t, s, "lin", "linear")
	jira := mustTracker(t, s, "jira", "jira")
	p := mustProject(t, s)
	q := mustProject(t, s)

	got, err := s.GetProjectTracker(ctx, p.ID)
	if err != nil || got.ConnectionID != nil || got.Scope != "" || got.Filter != "" {
		t.Fatalf("a new project's tracker = %+v, %v; want the primary repository's host", got, err)
	}
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{Scope: "FL"}, "ana"); err == nil {
		t.Error("a scope without a connection was stored")
	}
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL"}, " "); err == nil {
		t.Error("an empty actor was accepted")
	}
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL"}, "ana"); err != nil {
		t.Fatal(err)
	}
	// The same filter again records nothing; a new one is a change.
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL"}, "bo"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL", Filter: `{"labels":{}}`}, "bo"); err != nil {
		t.Fatal(err)
	}

	// One project at most takes a connection's scope.
	if _, err := s.SetProjectTracker(ctx, q.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL"}, "ana"); !errors.Is(err, ErrTrackerScopeTaken) {
		t.Fatalf("shared scope err = %v, want ErrTrackerScopeTaken", err)
	}
	if _, err := s.SetProjectTracker(ctx, q.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "OTHER"}, "ana"); err != nil {
		t.Fatalf("another scope of the connection: %v", err)
	}
	if _, err := s.SetProjectTracker(ctx, q.ID, ProjectTracker{ConnectionID: uuidPtr(uuid.New()), Scope: "X"}, "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown connection err = %v, want ErrNotFound", err)
	}

	// A connection a project names cannot be deleted.
	if err := s.DeleteTrackerConnection(ctx, lin.ID); !errors.Is(err, ErrTrackerConnectionInUse) {
		t.Errorf("delete of a used connection err = %v, want ErrTrackerConnectionInUse", err)
	}
	if projects, err := s.ListProjectsOfTrackerConnection(ctx, lin.ID); err != nil || len(projects) != 2 {
		t.Errorf("projects of the connection = %+v, %v; want two", projects, err)
	}
	if rec, _ := s.GetTrackerConnection(ctx, lin.ID); rec.ProjectCount != 2 {
		t.Errorf("project count = %d, want 2", rec.ProjectCount)
	}

	// With issues, the project may change its filter and nothing else.
	mustIssue(t, s, p.ID, domain.IssueDraft)
	if _, err := s.SetProjectTracker(ctx, p.ID, ProjectTracker{ConnectionID: &lin.ID, Scope: "FL", Filter: "{}"}, "ana"); err != nil {
		t.Errorf("a filter change with issues: %v", err)
	}
	for name, in := range map[string]ProjectTracker{
		"to the git host":    {},
		"to another scope":   {ConnectionID: &lin.ID, Scope: "ZZ"},
		"to another tracker": {ConnectionID: &jira.ID, Scope: "FL"},
	} {
		if _, err := s.SetProjectTracker(ctx, p.ID, in, "ana"); !errors.Is(err, ErrTrackerSwitchWithIssues) {
			t.Errorf("%s with issues: err = %v, want ErrTrackerSwitchWithIssues", name, err)
		}
	}
	// A project with issues on the git host cannot move to a tracker either.
	r := mustProject(t, s)
	mustIssue(t, s, r.ID, domain.IssueDraft)
	if _, err := s.SetProjectTracker(ctx, r.ID, ProjectTracker{ConnectionID: &jira.ID, Scope: "ABC"}, "ana"); !errors.Is(err, ErrTrackerSwitchWithIssues) {
		t.Errorf("git host to tracker with issues: err = %v, want ErrTrackerSwitchWithIssues", err)
	}

	changes, err := s.ListProjectSettingChanges(ctx, p.ID)
	if err != nil || len(changes) != 3 {
		t.Fatalf("changes = %+v, %v; want three (set, filter, filter), none for the repeat or the refusals", changes, err)
	}
	if c := changes[2]; c.Setting != SettingTracker || c.OldValue != "primary repository's host" || c.ChangedBy != "ana" {
		t.Errorf("first change = %+v", c)
	}

	// Moving back to the git host with no issues clears scope and filter.
	if _, err := s.SetProjectTracker(ctx, q.ID, ProjectTracker{}, "ana"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProjectTracker(ctx, q.ID); got.ConnectionID != nil || got.Scope != "" {
		t.Errorf("tracker after clearing = %+v", got)
	}
}

func uuidPtr(id uuid.UUID) *uuid.UUID { return &id }
