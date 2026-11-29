// Package hints carries provider hints (D152, D155) from the webhook receiver
// to the loops that poll: intake, the merge watcher and the wait for a
// commit's CI. A hint only says that a repository or one object of it
// changed. It wakes a loop before its poll interval, and the loop still reads
// the state from the provider, so a lost hint costs latency and never data.
package hints

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// maxPending bounds the hints one subscriber holds between reads. Past it,
// further hints are dropped: the subscriber is behind, and its poll catches up.
const maxPending = 1024

// Filter selects the hints a subscriber wants.
type Filter struct {
	// Repo, when set, matches one repository (case-insensitively); empty matches all.
	Repo string
	// Kinds, when set, matches only those kinds; empty matches all.
	Kinds []domain.HintKind
}

func (f Filter) matches(h domain.ProviderHint) bool {
	if f.Repo != "" && !strings.EqualFold(f.Repo, h.Repo) {
		return false
	}
	if len(f.Kinds) == 0 {
		return true
	}
	for _, k := range f.Kinds {
		if k == h.Kind {
			return true
		}
	}
	return false
}

// Bus delivers hints to subscribers in this process. The zero value is not
// usable; a nil *Bus is, and delivers nothing, so a loop works the same with
// no receiver configured.
type Bus struct {
	mu   sync.Mutex
	subs map[*Sub]struct{}
}

// NewBus returns an empty bus.
func NewBus() *Bus { return &Bus{subs: map[*Sub]struct{}{}} }

// Sub is one subscriber's coalescing queue of hints.
type Sub struct {
	bus    *Bus
	filter Filter
	wake   chan struct{}

	mu      sync.Mutex
	pending map[domain.ProviderHint]struct{}
}

// Subscribe returns a subscriber for the hints f selects; call Close when done.
func (b *Bus) Subscribe(f Filter) *Sub {
	s := &Sub{bus: b, filter: f, wake: make(chan struct{}, 1), pending: map[domain.ProviderHint]struct{}{}}
	if b != nil {
		b.mu.Lock()
		b.subs[s] = struct{}{}
		b.mu.Unlock()
	}
	return s
}

// Close stops delivery to s.
func (s *Sub) Close() {
	if s.bus == nil {
		return
	}
	s.bus.mu.Lock()
	delete(s.bus.subs, s)
	s.bus.mu.Unlock()
}

// Publish hands h to every subscriber whose filter matches. It never blocks.
func (b *Bus) Publish(h domain.ProviderHint) {
	if b == nil {
		return
	}
	h.ID = 0 // identical hints coalesce
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		if !s.filter.matches(h) {
			continue
		}
		s.mu.Lock()
		if len(s.pending) < maxPending {
			s.pending[h] = struct{}{}
		}
		s.mu.Unlock()
		select {
		case s.wake <- struct{}{}:
		default: // already pending
		}
	}
}

// Drain returns the hints that arrived since the last call, without repeats.
func (s *Sub) Drain() []domain.ProviderHint {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.ProviderHint, 0, len(s.pending))
	for h := range s.pending {
		out = append(out, h)
	}
	clear(s.pending)
	return out
}

// Wait blocks until d passes, ctx ends, or hints arrive for which match (all
// when nil) is true. It returns those hints, or nil when d passed; hints that
// do not match are discarded. A subscriber of a nil Bus waits out d.
func (s *Sub) Wait(ctx context.Context, d time.Duration, match func(domain.ProviderHint) bool) ([]domain.ProviderHint, error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, nil
		case <-s.wake:
			var got []domain.ProviderHint
			for _, h := range s.Drain() {
				if match == nil || match(h) {
					got = append(got, h)
				}
			}
			if len(got) > 0 {
				return got, nil
			}
		}
	}
}

// Listen publishes the hints the receiver announces on Postgres until ctx
// ends, reconnecting after errors. connect opens a connection to the database.
// A hint announced while it reconnects is lost, which the polls make up for.
func (b *Bus) Listen(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), log *slog.Logger) {
	for ctx.Err() == nil {
		if err := b.listen(ctx, connect, log); err != nil && ctx.Err() == nil {
			log.Warn("provider hints: listen", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (b *Bus) listen(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), log *slog.Logger) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "LISTEN "+store.HintChannel); err != nil {
		return err
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var h domain.ProviderHint
		if err := json.Unmarshal([]byte(n.Payload), &h); err != nil || !h.Kind.Valid() {
			log.Warn("provider hints: unreadable notification", "payload", n.Payload, "error", err)
			continue
		}
		b.Publish(h)
	}
}
