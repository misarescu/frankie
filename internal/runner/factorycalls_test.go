package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// factoryRequest waits for the factory_call event of a call and returns it.
func factoryRequest(t *testing.T, log *EventLog) FactoryCall {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		events, _, _ := log.after(0)
		for _, e := range events {
			if e.Type == domain.EventFactoryCall {
				var p FactoryCall
				if err := json.Unmarshal(e.Payload, &p); err != nil || p.RequestID == "" {
					t.Fatalf("payload = %s", e.Payload)
				}
				return p
			}
		}
	}
	t.Fatal("no factory_call event")
	return FactoryCall{}
}

// M17, D211: a call is announced as an event with its tool and arguments, and
// returns what the control plane answers.
func TestFactoryCallsCallAndResolve(t *testing.T) {
	log := NewEventLog(time.Now)
	f := newFactoryCalls(log, make(chan struct{}))
	type result struct {
		text string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		text, err := f.call(t.Context(), "stage_status", json.RawMessage(`{"stage":"staging"}`))
		got <- result{text, err}
	}()
	p := factoryRequest(t, log)
	if p.Tool != "stage_status" || string(p.Arguments) != `{"stage":"staging"}` {
		t.Errorf("event = %+v", p)
	}
	if err := f.resolve("nope", "x", ""); !errors.Is(err, ErrUnknownFactoryCall) {
		t.Errorf("unknown call: %v", err)
	}
	if err := f.resolve(p.RequestID, `{"deployed":true}`, ""); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r.err != nil || r.text != `{"deployed":true}` {
		t.Errorf("result = %+v", r)
	}
	if err := f.resolve(p.RequestID, "again", ""); !errors.Is(err, ErrUnknownFactoryCall) {
		t.Errorf("a second result: %v", err)
	}
}

func TestFactoryCallsFailureEndAndTimeout(t *testing.T) {
	tests := []struct {
		name  string
		end   func(f *factoryCalls, id string, ended chan struct{})
		check func(error) bool
	}{
		{"failure", func(f *factoryCalls, id string, _ chan struct{}) { _ = f.resolve(id, "", "no gate waits") },
			func(err error) bool { return err != nil && err.Error() == "no gate waits" }},
		{"session ended", func(_ *factoryCalls, _ string, ended chan struct{}) { close(ended) },
			func(err error) bool { return errors.Is(err, errSessionEnded) }},
		{"no answer", func(*factoryCalls, string, chan struct{}) {},
			func(err error) bool { return err != nil && strings.Contains(err.Error(), "did not answer") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := NewEventLog(time.Now)
			ended := make(chan struct{})
			f := newFactoryCalls(log, ended)
			f.wait = 100 * time.Millisecond
			got := make(chan error, 1)
			go func() {
				_, err := f.call(context.Background(), "release_status", json.RawMessage(`{}`))
				got <- err
			}()
			tt.end(f, factoryRequest(t, log).RequestID, ended)
			if err := <-got; !tt.check(err) {
				t.Errorf("err = %v", err)
			}
		})
	}
}
