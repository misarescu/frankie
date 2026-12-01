package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/misarescu/frankie/internal/domain"
)

func webhookFixture(t *testing.T, s *Store) (GitConnectionRecord, domain.Repository) {
	t.Helper()
	ctx := t.Context()
	conn, err := s.CreateGitConnection(ctx, NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := s.CreateRepositoryWithProject(ctx, NewRepository{ConnectionID: conn.ID, FullName: "acme/Widgets",
		BaseBranch: "main", ProjectName: "Widgets", ProjectKeyPrefix: "wid"})
	if err != nil {
		t.Fatal(err)
	}
	return conn, detail.Repository
}

func TestWebhookSecret(t *testing.T) {
	s := newTestStore(t)
	conn, _ := webhookFixture(t, s)
	got, err := s.GetWebhookSecret(t.Context(), conn.ID)
	if err != nil || len(got.Encrypted) != 0 || got.Provider != domain.GitProviderGitHub {
		t.Fatalf("new connection = %+v, %v; want no secret", got, err)
	}
	if err := s.SetWebhookSecret(t.Context(), conn.ID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetWebhookSecret(t.Context(), conn.ID)
	if string(got.Encrypted) != "sealed" {
		t.Errorf("secret = %q, want sealed", got.Encrypted)
	}
	rec, err := s.GetGitConnection(t.Context(), conn.ID)
	if err != nil || !rec.WebhookSecretSet() {
		t.Errorf("GetGitConnection secret set = %v, %v; want true", rec.WebhookSecretSet(), err)
	}
	if !rec.UpdatedAt.Equal(conn.UpdatedAt) {
		t.Error("setting the secret changed updated_at, which keys the connector cache")
	}
	if _, err := s.GetWebhookSecret(t.Context(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown connection err = %v, want ErrNotFound", err)
	}
	if err := s.SetWebhookSecret(t.Context(), uuid.New(), []byte("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("set on unknown connection err = %v, want ErrNotFound", err)
	}
}

// D152: a delivery records a hint and announces it; a replay records nothing.
func TestRecordWebhookDelivery(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, _ := webhookFixture(t, s)

	listener, err := pgx.ConnectConfig(ctx, s.Pool().Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close(context.Background()) }()
	if _, err := listener.Exec(ctx, "LISTEN "+HintChannel); err != nil {
		t.Fatal(err)
	}

	d := WebhookDelivery{ConnectionID: conn.ID, Provider: domain.GitProviderGitHub, DeliveryID: "d-1", Hints: []domain.ProviderHint{
		{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "abc123"},
		{Repo: "acme/other", Kind: domain.HintIssue, Number: 4}, // not a repository of the connection
	}}
	recorded, err := s.RecordWebhookDelivery(ctx, d)
	if err != nil || !recorded {
		t.Fatalf("first delivery = %v, %v; want recorded", recorded, err)
	}
	hints, err := s.ListProviderHints(ctx, conn.ID)
	if err != nil || len(hints) != 1 || hints[0].Kind != domain.HintCI || hints[0].SHA != "abc123" || hints[0].Repo != "acme/widgets" {
		t.Fatalf("hints = %+v, %v; want the one for the connection's repository", hints, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := listener.WaitForNotification(waitCtx)
	if err != nil || n.Channel != HintChannel {
		t.Fatalf("notification = %+v, %v", n, err)
	}

	recorded, err = s.RecordWebhookDelivery(ctx, d)
	if err != nil || recorded {
		t.Fatalf("replay = %v, %v; want dropped", recorded, err)
	}
	if hints, _ = s.ListProviderHints(ctx, conn.ID); len(hints) != 1 {
		t.Errorf("a replay recorded a second hint: %+v", hints)
	}

	// The same ID from another provider is another delivery.
	d.Provider = domain.GitProviderGitLab
	if recorded, err = s.RecordWebhookDelivery(ctx, d); err != nil || !recorded {
		t.Errorf("same ID, other provider = %v, %v; want recorded", recorded, err)
	}
}

func TestPruneWebhookRecords(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, _ := webhookFixture(t, s)
	d := WebhookDelivery{ConnectionID: conn.ID, Provider: domain.GitProviderGitHub, DeliveryID: "old",
		Hints: []domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintIssue, Number: 1}}}
	if _, err := s.RecordWebhookDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneWebhookRecords(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if hints, _ := s.ListProviderHints(ctx, conn.ID); len(hints) != 1 {
		t.Fatalf("pruned a fresh hint: %+v", hints)
	}
	if err := s.PruneWebhookRecords(ctx, time.Now().Add(ProviderHintRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if hints, _ := s.ListProviderHints(ctx, conn.ID); len(hints) != 0 {
		t.Errorf("kept a hint past its retention: %+v", hints)
	}
	if recorded, _ := s.RecordWebhookDelivery(ctx, d); recorded != false {
		t.Error("the delivery ID was forgotten after a day; it is kept for a week")
	}
	if err := s.PruneWebhookRecords(ctx, time.Now().Add(WebhookDeliveryRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if recorded, _ := s.RecordWebhookDelivery(ctx, d); !recorded {
		t.Error("the delivery ID was kept past its retention")
	}
}

func TestRepositoryWebhook(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, repo := webhookFixture(t, s)
	if err := s.SetRepositoryWebhook(ctx, repo.ID, WebhookError, "", "403 forbidden"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRepositoryWebhook(ctx, repo.ID, WebhookRegistered, "42", ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListRepositoryWebhooks(ctx)
	if err != nil || len(got) != 1 || got[repo.ID].Status != WebhookRegistered || got[repo.ID].HookID != "42" || got[repo.ID].Message != "" {
		t.Fatalf("webhooks = %+v, %v; want the later result only", got, err)
	}
	if err := s.SetRepositoryWebhook(ctx, repo.ID, "weird", "", ""); err == nil {
		t.Error("an unknown status was accepted")
	}
	repos, err := s.ListConnectionRepositories(ctx, conn.ID)
	if err != nil || len(repos) != 1 || repos[0].ID != repo.ID {
		t.Errorf("ListConnectionRepositories = %+v, %v", repos, err)
	}
}

func TestLastWebhookDeliveries(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	conn, repo := webhookFixture(t, s)

	byConn, byRepo, err := s.LastWebhookDeliveries(ctx)
	if err != nil || len(byConn) != 0 || len(byRepo) != 0 {
		t.Fatalf("before any delivery = %v, %v, %v; want nothing", byConn, byRepo, err)
	}

	if _, err := s.RecordWebhookDelivery(ctx, WebhookDelivery{ConnectionID: conn.ID, Provider: domain.GitProviderGitHub, DeliveryID: "d-known",
		Hints: []domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintIssue, Number: 1}}}); err != nil {
		t.Fatal(err)
	}
	// A delivery for a repository the connection lacks still counts for the connection.
	if _, err := s.RecordWebhookDelivery(ctx, WebhookDelivery{ConnectionID: conn.ID, Provider: domain.GitProviderGitHub, DeliveryID: "d-other",
		Hints: []domain.ProviderHint{{Repo: "acme/other", Kind: domain.HintIssue, Number: 2}}}); err != nil {
		t.Fatal(err)
	}
	// A second connection's copy of d-known is a replay: it is attributed to the first.
	other, err := s.CreateGitConnection(ctx, NewGitConnection{Name: "Old hook", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc"), CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err := s.RecordWebhookDelivery(ctx, WebhookDelivery{ConnectionID: other.ID, Provider: domain.GitProviderGitHub, DeliveryID: "d-known"}); err != nil || recorded {
		t.Fatalf("replay = %v, %v", recorded, err)
	}

	byConn, byRepo, err = s.LastWebhookDeliveries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := byConn[conn.ID]; !ok || len(byConn) != 1 {
		t.Errorf("by connection = %v; want only the connection that recorded", byConn)
	}
	if _, ok := byRepo[repo.ID]; !ok || len(byRepo) != 1 {
		t.Errorf("by repository = %v; want only acme/widgets", byRepo)
	}
}
