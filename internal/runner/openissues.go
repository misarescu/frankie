package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner/askhuman"
)

// ErrUnknownIssueRequest is returned for an outcome of no waiting request.
var ErrUnknownIssueRequest = errors.New("runner: no such open-issue request is waiting")

// openIssueWait bounds how long a request waits for the control plane: it
// writes the issue to the git host and answers within seconds, so a longer wait
// means the answer is lost and the agent is better told than held.
const openIssueWait = 2 * time.Minute

// issueOutcome is the control plane's answer to one open-issue request.
type issueOutcome struct {
	opened askhuman.Opened
	err    error
}

// openIssues are a session's waiting open-issue requests: each is announced as
// an open_issue event and waits for the control plane's IssueOpened, which
// carries the issue it wrote. The runner never writes to the git host itself.
type openIssues struct {
	log   *EventLog
	ended <-chan struct{}
	wait  time.Duration

	mu      sync.Mutex
	pending map[string]chan issueOutcome
}

func newOpenIssues(log *EventLog, ended <-chan struct{}) *openIssues {
	return &openIssues{log: log, ended: ended, wait: openIssueWait, pending: map[string]chan issueOutcome{}}
}

// open announces the request and waits for its outcome.
func (o *openIssues) open(ctx context.Context, req domain.AgentIssueRequest) (askhuman.Opened, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return askhuman.Opened{}, err
	}
	id := hex.EncodeToString(b)
	outcome := make(chan issueOutcome, 1)
	o.mu.Lock()
	o.pending[id] = outcome
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.pending, id)
		o.mu.Unlock()
	}()
	o.log.Append(domain.EventOpenIssue, OpenIssue{RequestID: id, Type: req.Type, Title: req.Title, Body: req.Body})
	timer := time.NewTimer(o.wait)
	defer timer.Stop()
	select {
	case r := <-outcome:
		return r.opened, r.err
	case <-o.ended:
		return askhuman.Opened{}, errSessionEnded
	case <-timer.C:
		return askhuman.Opened{}, fmt.Errorf("the control plane did not answer within %s", o.wait)
	case <-ctx.Done():
		return askhuman.Opened{}, ctx.Err()
	}
}

// resolve delivers the control plane's outcome to a waiting request: the issue
// it wrote, or failure, why it wrote none.
func (o *openIssues) resolve(id string, opened askhuman.Opened, failure string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	ch, ok := o.pending[id]
	if !ok {
		return ErrUnknownIssueRequest
	}
	delete(o.pending, id)
	r := issueOutcome{opened: opened}
	if failure != "" {
		r.err = errors.New(failure)
	}
	ch <- r
	return nil
}
