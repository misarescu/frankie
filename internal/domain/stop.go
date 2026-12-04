package domain

import (
	"errors"
	"fmt"
)

// ErrCannotStop reports an issue whose run a person cannot stop.
var ErrCannotStop = errors.New("cannot stop issue")

// CheckStop says whether a person may stop an issue's run (D226): the issue
// runs, or its run waits for a person. A queued issue's change request is on
// the merge queue, which a stop would leave behind; a draft or ready issue
// has no run to stop.
func CheckStop(is Issue) error {
	switch is.Status {
	case IssueRunning, IssueAwaitingHuman:
		return nil
	case IssueQueued:
		return fmt.Errorf("%w: %s is on the merge queue; let it merge or cancel it", ErrCannotStop, is.Key)
	}
	return fmt.Errorf("%w: %s is %s; only a running issue is stopped", ErrCannotStop, is.Key, is.Status)
}
