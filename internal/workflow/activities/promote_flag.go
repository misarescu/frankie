package activities

import (
	"context"
	"encoding/json"

	"github.com/misarescu/frankie/internal/drivers"
)

// PromoteFlag asks the stage's driver to move the flag to the step (D161),
// e.g. commit the flag's new definition to the flag file, and returns the state
// the driver keeps for the step's deployment. It returns once the change is
// made; AwaitFlag waits for the stage to serve it. A retry promotes again,
// which drivers take as the same change.
func (a *Activities) PromoteFlag(ctx context.Context, s FlagStep) (json.RawMessage, error) {
	t, err := a.resolveFlagStep(ctx, s)
	if err != nil {
		return nil, err
	}
	st := s.Step()
	state, err := t.driver.Promote(ctx, t.request, drivers.RolloutStep{Name: st.Name, Percentage: st.Percentage, Flag: string(t.flag.Key)})
	if err != nil {
		return nil, driverError("promote "+string(t.flag.Key)+" on "+s.Stage.Name, err)
	}
	return json.RawMessage(state), nil
}

// RollbackFlag puts the flag back to what it was before the step moved it,
// when the step's promotion did not come to be served (D161).
func (a *Activities) RollbackFlag(ctx context.Context, s FlagStep) error {
	t, err := a.resolveFlagStep(ctx, s)
	if err != nil {
		return err
	}
	if _, err := t.driver.Rollback(ctx, t.request); err != nil {
		return driverError("roll back "+string(t.flag.Key)+" on "+s.Stage.Name, err)
	}
	return nil
}
