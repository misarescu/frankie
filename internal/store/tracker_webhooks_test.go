package store

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// trackerHookFixture creates a Jira connection and a project that takes issues
// from its FS scope.
func trackerHookFixture(t *testing.T, s *Store) (TrackerConnectionRecord, domain.Project) {
	t.Helper()
	conn := mustTracker(t, s, "jira-fs", "jira")
	p, err := s.CreateProject(t.Context(), "Frankie Sandbox", "fs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectTracker(t.Context(), p.ID, ProjectTracker{ConnectionID: &conn.ID, Scope: "FS"}, "mihai"); err != nil {
		t.Fatal(err)
	}
	return conn, p
}

func TestTrackerWebhookSecretAndResult(t *testing.T) { // M19, D238
	ctx := t.Context()
	s := newTestStore(t)
	conn := mustTracker(t, s, "linear-main", "linear")

	got, err := s.GetTrackerWebhookSecret(ctx, conn.ID)
	if err != nil || got.Kind != "linear" || got.AuthType != "token" || len(got.Encrypted) != 0 {
		t.Fatalf("before = %+v, %v; want a linear token connection with no secret", got, err)
	}
	if _, err := s.GetTrackerWebhookSecret(ctx, uuid.New()); err == nil {
		t.Error("an unknown connection has a secret")
	}
	if err := s.SetTrackerWebhookSecret(ctx, conn.ID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetTrackerWebhookSecret(ctx, conn.ID); string(got.Encrypted) != "sealed" {
		t.Errorf("secret = %q, want sealed", got.Encrypted)
	}
	if err := s.SetTrackerWebhookSecret(ctx, uuid.New(), []byte("x")); err == nil {
		t.Error("a secret was set on an unknown connection")
	}

	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	if err := s.SetTrackerWebhookResult(ctx, conn.ID, &exp, "FS: forbidden"); err != nil {
		t.Fatal(err)
	}
	rec, err := s.GetTrackerConnection(ctx, conn.ID)
	if err != nil || rec.WebhookExpiresAt == nil || !rec.WebhookExpiresAt.Equal(exp) || rec.WebhookError != "FS: forbidden" {
		t.Fatalf("after a result = %+v, %v", rec, err)
	}
	if !rec.UpdatedAt.Equal(conn.UpdatedAt) {
		t.Error("recording a webhook result bumped updated_at, which keys the connector cache")
	}
	if err := s.SetTrackerWebhookResult(ctx, conn.ID, nil, ""); err != nil {
		t.Fatal(err)
	}
	if rec, _ = s.GetTrackerConnection(ctx, conn.ID); rec.WebhookExpiresAt != nil || rec.WebhookError != "" {
		t.Errorf("a clean result left %+v", rec)
	}
}

func TestListTrackerConnectionScopes(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, _ := trackerHookFixture(t, s)
	p2, err := s.CreateProject(ctx, "Second", "sec")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectTracker(ctx, p2.ID, ProjectTracker{ConnectionID: &conn.ID, Scope: "OPS"}, "mihai"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "Plain", "pl"); err != nil { // a git host project names no tracker
		t.Fatal(err)
	}
	scopes, err := s.ListTrackerConnectionScopes(ctx, conn.ID)
	if err != nil || len(scopes) != 2 || scopes[0] != "FS" || scopes[1] != "OPS" {
		t.Errorf("scopes = %v, %v; want FS and OPS", scopes, err)
	}
}

func TestRecordTrackerWebhookDelivery(t *testing.T) { // M19, D238
	ctx := t.Context()
	s := newTestStore(t)
	conn, _ := trackerHookFixture(t, s)

	d := TrackerWebhookDelivery{ConnectionID: conn.ID, Kind: "jira", DeliveryID: "j-1", Scopes: []string{"fs", "FS", "OTHER", ""}}
	recorded, err := s.RecordTrackerWebhookDelivery(ctx, d)
	if err != nil || !recorded {
		t.Fatalf("record = %v, %v", recorded, err)
	}
	hints, err := s.ListTrackerProviderHints(ctx, conn.ID)
	if err != nil || len(hints) != 1 {
		t.Fatalf("hints = %+v, %v; want one, for the scope a project uses, once", hints, err)
	}
	if h := hints[0]; h.Kind != domain.HintIssue || h.Scope != "fs" || h.TrackerConnection != conn.ID.String() || h.Repo != "" {
		t.Errorf("hint = %+v", h)
	}
	if recorded, err = s.RecordTrackerWebhookDelivery(ctx, d); err != nil || recorded {
		t.Errorf("replay = %v, %v; want dropped", recorded, err)
	}
	if hints, _ = s.ListTrackerProviderHints(ctx, conn.ID); len(hints) != 1 {
		t.Errorf("a replay added hints: %+v", hints)
	}

	last, err := s.LastTrackerWebhookDeliveries(ctx)
	if err != nil || last[conn.ID].IsZero() || len(last) != 1 {
		t.Errorf("last = %v, %v", last, err)
	}
	// Tracker deliveries have no git connection: the git summaries ignore them.
	if byConn, byRepo, err := s.LastWebhookDeliveries(ctx); err != nil || len(byConn) != 0 || len(byRepo) != 0 {
		t.Errorf("git last deliveries = %v, %v, %v; want none", byConn, byRepo, err)
	}

	// Deleting the connection removes its deliveries and hints.
	var n int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM provider_hints WHERE tracker_connection_id = $1`, conn.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("hint rows = %d, %v", n, err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE projects SET tracker_connection_id = NULL, tracker_scope = ''`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTrackerConnection(ctx, conn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool().QueryRow(ctx, `SELECT (SELECT count(*) FROM provider_hints) + (SELECT count(*) FROM webhook_deliveries)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left after the connection was deleted = %d, %v", n, err)
	}
}

func TestPruneRemovesTrackerRecords(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, _ := trackerHookFixture(t, s)
	if _, err := s.RecordTrackerWebhookDelivery(ctx, TrackerWebhookDelivery{ConnectionID: conn.ID, Kind: "jira", DeliveryID: "old", Scopes: []string{"FS"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneWebhookRecords(ctx, time.Now().Add(WebhookDeliveryRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if hints, _ := s.ListTrackerProviderHints(ctx, conn.ID); len(hints) != 0 {
		t.Errorf("hints after prune = %+v", hints)
	}
	if recorded, err := s.RecordTrackerWebhookDelivery(ctx, TrackerWebhookDelivery{ConnectionID: conn.ID, Kind: "jira", DeliveryID: "old", Scopes: []string{"FS"}}); err != nil || !recorded {
		t.Errorf("a pruned delivery is not remembered: recorded = %v, %v", recorded, err)
	}
}

func TestHintRowsNameOneConnection(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, _ := trackerHookFixture(t, s)
	git, _ := webhookFixture(t, s)
	for name, q := range map[string]string{
		"a hint with neither":     `INSERT INTO provider_hints (kind) VALUES ('issue')`,
		"a hint with both":        `INSERT INTO provider_hints (connection_id, tracker_connection_id, kind) VALUES ('` + git.ID.String() + `', '` + conn.ID.String() + `', 'issue')`,
		"a delivery with neither": `INSERT INTO webhook_deliveries (provider, delivery_id) VALUES ('jira', 'x')`,
	} {
		if _, err := s.Pool().Exec(ctx, q); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
}
