package runner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner/askhuman"
)

// requestID waits for the open_issue event of a request and returns its id.
func requestID(t *testing.T, log *EventLog) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		events, _, _ := log.after(0)
		for _, e := range events {
			if e.Type == domain.EventOpenIssue {
				var p OpenIssue
				if err := json.Unmarshal(e.Payload, &p); err != nil || p.RequestID == "" || p.Title != "Retry flake" {
					t.Fatalf("payload = %s", e.Payload)
				}
				return p.RequestID
			}
		}
	}
	t.Fatal("no open_issue event")
	return ""
}

func TestOpenIssuesOpenAndResolve(t *testing.T) {
	log := NewEventLog(time.Now)
	o := newOpenIssues(log, make(chan struct{}))
	type result struct {
		opened askhuman.Opened
		err    error
	}
	got := make(chan result, 1)
	go func() {
		op, err := o.open(t.Context(), domain.AgentIssueRequest{Type: domain.IssueTask, Title: "Retry flake", Body: "b"})
		got <- result{op, err}
	}()
	id := requestID(t, log)
	if err := o.resolve("nope", askhuman.Opened{Key: "gc-1"}, ""); !errors.Is(err, ErrUnknownIssueRequest) {
		t.Errorf("unknown request: %v", err)
	}
	if err := o.resolve(id, askhuman.Opened{Key: "gc-7", URL: "u"}, ""); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r.err != nil || r.opened.Key != "gc-7" || r.opened.URL != "u" {
		t.Errorf("result = %+v", r)
	}
	if err := o.resolve(id, askhuman.Opened{Key: "gc-7"}, ""); !errors.Is(err, ErrUnknownIssueRequest) {
		t.Errorf("a second outcome: %v", err)
	}
}

func TestOpenIssuesFailureEndAndTimeout(t *testing.T) {
	tests := []struct {
		name  string
		end   func(o *openIssues, id string, ended chan struct{})
		check func(error) bool
	}{
		{"failure", func(o *openIssues, id string, _ chan struct{}) { _ = o.resolve(id, askhuman.Opened{}, "limit reached") },
			func(err error) bool { return err != nil && err.Error() == "limit reached" }},
		{"session ended", func(_ *openIssues, _ string, ended chan struct{}) { close(ended) },
			func(err error) bool { return errors.Is(err, errSessionEnded) }},
		{"no answer", func(*openIssues, string, chan struct{}) {},
			func(err error) bool { return err != nil && strings.Contains(err.Error(), "did not answer") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := NewEventLog(time.Now)
			ended := make(chan struct{})
			o := newOpenIssues(log, ended)
			o.wait = 100 * time.Millisecond
			got := make(chan error, 1)
			go func() {
				_, err := o.open(context.Background(), domain.AgentIssueRequest{Type: domain.IssueBug, Title: "Retry flake"})
				got <- err
			}()
			tt.end(o, requestID(t, log), ended)
			if err := <-got; !tt.check(err) {
				t.Errorf("err = %v", err)
			}
		})
	}
}
