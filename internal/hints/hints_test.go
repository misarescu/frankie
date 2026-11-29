package hints

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestSubscribeFilters(t *testing.T) {
	b := NewBus()
	all := b.Subscribe(Filter{})
	repo := b.Subscribe(Filter{Repo: "Acme/Widgets", Kinds: []domain.HintKind{domain.HintCI}})
	defer all.Close()
	defer repo.Close()

	b.Publish(domain.ProviderHint{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "abc"})
	b.Publish(domain.ProviderHint{Repo: "acme/widgets", Kind: domain.HintIssue, Number: 1})
	b.Publish(domain.ProviderHint{Repo: "acme/other", Kind: domain.HintCI, SHA: "def"})

	if got := all.Drain(); len(got) != 3 {
		t.Errorf("unfiltered subscriber got %d hints, want 3: %+v", len(got), got)
	}
	got := repo.Drain()
	if len(got) != 1 || got[0].SHA != "abc" {
		t.Errorf("filtered subscriber got %+v, want the one CI hint of its repository", got)
	}
	if got := repo.Drain(); len(got) != 0 {
		t.Errorf("a second Drain returned %+v, want nothing", got)
	}
}

func TestPublishCoalesces(t *testing.T) {
	b := NewBus()
	s := b.Subscribe(Filter{})
	defer s.Close()
	for i := range 50 {
		b.Publish(domain.ProviderHint{ID: int64(i), Repo: "acme/widgets", Kind: domain.HintIssue, Number: 7})
	}
	if got := s.Drain(); len(got) != 1 {
		t.Errorf("50 hints for one issue drained as %d, want 1", len(got))
	}
}

func TestCloseStopsDelivery(t *testing.T) {
	b := NewBus()
	s := b.Subscribe(Filter{})
	s.Close()
	b.Publish(domain.ProviderHint{Repo: "acme/widgets", Kind: domain.HintIssue})
	if got := s.Drain(); len(got) != 0 {
		t.Errorf("a closed subscriber got %+v", got)
	}
}

func TestWait(t *testing.T) {
	b := NewBus()
	s := b.Subscribe(Filter{Repo: "acme/widgets"})
	defer s.Close()

	t.Run("a hint cuts the wait short", func(t *testing.T) {
		go func() {
			time.Sleep(20 * time.Millisecond)
			b.Publish(domain.ProviderHint{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "abc"})
		}()
		start := time.Now()
		got, err := s.Wait(t.Context(), time.Minute, nil)
		if err != nil || len(got) != 1 || time.Since(start) > 10*time.Second {
			t.Fatalf("Wait = %+v, %v after %s; want the hint soon", got, err, time.Since(start))
		}
	})

	t.Run("hints that do not match keep it waiting", func(t *testing.T) {
		b.Publish(domain.ProviderHint{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "other"})
		got, err := s.Wait(t.Context(), 100*time.Millisecond, func(h domain.ProviderHint) bool { return h.SHA == "abc" })
		if err != nil || got != nil {
			t.Fatalf("Wait = %+v, %v; want the timer to end it with nothing", got, err)
		}
	})

	t.Run("the timer ends it", func(t *testing.T) {
		got, err := s.Wait(t.Context(), 20*time.Millisecond, nil)
		if err != nil || got != nil {
			t.Fatalf("Wait = %+v, %v; want nil, nil", got, err)
		}
	})

	t.Run("the context ends it", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := s.Wait(ctx, time.Minute, nil); err == nil {
			t.Fatal("Wait on a canceled context returned no error")
		}
	})
}

func TestNilBusWaitsOutTheTimer(t *testing.T) {
	var b *Bus
	s := b.Subscribe(Filter{})
	defer s.Close()
	b.Publish(domain.ProviderHint{Repo: "acme/widgets", Kind: domain.HintCI})
	got, err := s.Wait(t.Context(), 20*time.Millisecond, nil)
	if err != nil || got != nil {
		t.Fatalf("Wait on a nil bus = %+v, %v; want nil, nil", got, err)
	}
}

// D152: the receiver's NOTIFY reaches subscribers in the control plane.
func TestListenPublishesWhatTheReceiverRecords(t *testing.T) {
	url := storetest.DatabaseURL(t)
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	conn, err := st.CreateGitConnection(t.Context(), store.NewGitConnection{Name: "GitHub", Provider: domain.GitProviderGitHub,
		AuthType: domain.AuthTypeToken, EncryptedCredential: []byte("enc")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRepositoryWithProject(t.Context(), store.NewRepository{ConnectionID: conn.ID, FullName: "acme/widgets",
		ProjectName: "Widgets", ProjectKeyPrefix: "wid"}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := NewBus()
	sub := b.Subscribe(Filter{Repo: "acme/widgets", Kinds: []domain.HintKind{domain.HintCI}})
	defer sub.Close()
	go b.Listen(ctx, func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, url) }, quiet)

	// Listening starts a moment after Listen is called, so record until a hint arrives.
	deliveries := 0
	for range 100 {
		deliveries++
		_, err := st.RecordWebhookDelivery(ctx, store.WebhookDelivery{ConnectionID: conn.ID, Provider: domain.GitProviderGitHub,
			DeliveryID: fmt.Sprint("d-", deliveries),
			Hints:      []domain.ProviderHint{{Repo: "acme/widgets", Kind: domain.HintCI, SHA: "abc123"}}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := sub.Wait(ctx, 100*time.Millisecond, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > 0 {
			if got[0].SHA != "abc123" || got[0].Kind != domain.HintCI {
				t.Fatalf("hint = %+v", got[0])
			}
			return
		}
	}
	t.Fatal("no hint arrived through Postgres")
}
