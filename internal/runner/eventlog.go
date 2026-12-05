package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// Event is one normalized harness event. Seq is assigned by the EventLog.
type Event struct {
	Seq     int64
	Time    time.Time
	Type    domain.EventType
	Payload json.RawMessage
}

// EventLog is a session's append-only, in-memory event history. Readers can
// replay from any seq and then follow live appends. The log closes after a done
// event; later appends are dropped so done is always last.
type EventLog struct {
	mu      sync.Mutex
	events  []Event
	closed  bool
	changed chan struct{} // closed and replaced on every append
	last    time.Time
	now     func() time.Time
	redact  []redaction
}

// redaction replaces one secret value, as it is written in a JSON string, with
// a marker that names it.
type redaction struct{ needle, marker []byte }

// minRedacted is the shortest value that is replaced: a shorter one would
// match inside ordinary text and make events unreadable.
const minRedacted = 4

// Redact makes the log replace each value in secrets, wherever it appears in
// an event's payload, with [redacted:NAME] (M20, D248: the credentials of a
// Verify session, which the agent's commands read from their environment and
// may print). Call it before the first Append.
func (l *EventLog) Redact(secrets map[string]string) {
	var rs []redaction
	for name, value := range secrets {
		if len(value) < minRedacted {
			continue
		}
		// As json.Marshal writes it, which is also how Append wrote the payload.
		quoted, err := json.Marshal(value)
		if err != nil {
			continue
		}
		rs = append(rs, redaction{needle: quoted[1 : len(quoted)-1], marker: []byte("[redacted:" + name + "]")})
	}
	// Longest first, so a value that contains another is replaced whole.
	slices.SortFunc(rs, func(a, b redaction) int { return len(b.needle) - len(a.needle) })
	l.mu.Lock()
	l.redact = rs
	l.mu.Unlock()
}

// NewEventLog returns an empty log using now for timestamps.
func NewEventLog(now func() time.Time) *EventLog {
	return &EventLog{changed: make(chan struct{}), now: now, last: now()}
}

// Append adds an event and wakes readers. It returns false if the log is closed.
func (l *EventLog) Append(typ domain.EventType, payload any) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw, _ = json.Marshal(map[string]string{"message": "unencodable event payload", "detail": err.Error()})
		typ = domain.EventError
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	for _, r := range l.redact {
		raw = bytes.ReplaceAll(raw, r.needle, r.marker)
	}
	l.last = l.now()
	l.events = append(l.events, Event{Seq: int64(len(l.events)) + 1, Time: l.last, Type: typ, Payload: raw})
	if typ == domain.EventDone {
		l.closed = true
	}
	close(l.changed)
	l.changed = make(chan struct{})
	return true
}

// LastActivity is the time of the latest append (or creation).
func (l *EventLog) LastActivity() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// Closed reports whether the done event has been appended.
func (l *EventLog) Closed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// after returns events with seq > afterSeq, whether the log is closed, and a
// channel that is closed on the next append.
func (l *EventLog) after(afterSeq int64) ([]Event, bool, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	start := min(max(afterSeq, 0), int64(len(l.events)))
	out := make([]Event, len(l.events)-int(start))
	copy(out, l.events[start:])
	return out, l.closed, l.changed
}

// Follow calls send for every event after afterSeq, waiting for new events,
// until the done event has been sent (returns nil), send fails, or ctx ends.
func (l *EventLog) Follow(ctx context.Context, afterSeq int64, send func(Event) error) error {
	cursor := afterSeq
	for {
		events, closed, changed := l.after(cursor)
		for _, e := range events {
			if err := send(e); err != nil {
				return err
			}
			cursor = e.Seq
		}
		if closed {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
