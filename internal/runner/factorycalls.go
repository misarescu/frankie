package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// ErrUnknownFactoryCall is returned for a result of no waiting call.
var ErrUnknownFactoryCall = errors.New("runner: no such factory-driver call is waiting")

// factoryCallWait bounds how long a call waits for the control plane: it reads
// the store and answers within seconds, so a longer wait means the answer is
// lost and the agent is better told than held.
const factoryCallWait = 2 * time.Minute

// factoryOutcome is the control plane's answer to one factory-driver call.
type factoryOutcome struct {
	result string
	err    error
}

// factoryCalls are a session's waiting calls to the factory-driver server (M17,
// D211): each is announced as a factory_call event and waits for the control
// plane's ToolResult. One mechanism serves every tool, so a new tool needs
// nothing here. The runner holds no credential and reads no state of the
// factory itself.
type factoryCalls struct {
	log   *EventLog
	ended <-chan struct{}
	wait  time.Duration

	mu      sync.Mutex
	pending map[string]chan factoryOutcome
}

func newFactoryCalls(log *EventLog, ended <-chan struct{}) *factoryCalls {
	return &factoryCalls{log: log, ended: ended, wait: factoryCallWait, pending: map[string]chan factoryOutcome{}}
}

// call announces the call and waits for its result.
func (f *factoryCalls) call(ctx context.Context, tool string, arguments json.RawMessage) (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	outcome := make(chan factoryOutcome, 1)
	f.mu.Lock()
	f.pending[id] = outcome
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.pending, id)
		f.mu.Unlock()
	}()
	f.log.Append(domain.EventFactoryCall, FactoryCall{RequestID: id, Tool: tool, Arguments: arguments})
	timer := time.NewTimer(f.wait)
	defer timer.Stop()
	select {
	case r := <-outcome:
		return r.result, r.err
	case <-f.ended:
		return "", errSessionEnded
	case <-timer.C:
		return "", fmt.Errorf("the control plane did not answer within %s", f.wait)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// resolve delivers the control plane's result to a waiting call: what the tool
// returned, or failure, why it returned nothing.
func (f *factoryCalls) resolve(id, result, failure string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.pending[id]
	if !ok {
		return ErrUnknownFactoryCall
	}
	delete(f.pending, id)
	r := factoryOutcome{result: result}
	if failure != "" {
		r.err = errors.New(failure)
	}
	ch <- r
	return nil
}
