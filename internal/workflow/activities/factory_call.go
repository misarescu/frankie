package activities

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/store"
)

// FactoryScope is what a session's calls to the factory-driver server may
// reach (M17, D211): its project and, for a release agent, its release.
type FactoryScope struct {
	ProjectID uuid.UUID
	// ReleaseID is nil for a session that belongs to no release.
	ReleaseID *uuid.UUID
	// By names the agent; a proposal it records carries the name.
	By string
}

// FactoryDriver runs one tool of the factory-driver server for a session
// (internal/factorydriver); it returns the result as JSON text, or the reason
// the call failed, written for the agent to read.
type FactoryDriver interface {
	Call(ctx context.Context, scope FactoryScope, tool string, arguments json.RawMessage) (string, error)
}

// factoryCallTimeout bounds one call, inside the runner's wait for the answer.
const factoryCallTimeout = 30 * time.Second

// factoryCallEvent is the payload of the runner's factory_call event.
type factoryCallEvent struct {
	RequestID string          `json:"request_id"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// factoryCall handles a factory_call event of an agent's session (M17, D211):
// it runs the tool for the session's project and release and answers the
// runner with the result or the reason it failed. The event itself is the
// record of the call in the step's transcript. A call seen twice (a retried
// activity resuming its stream) runs again, which every tool allows: they read,
// or replace a proposal with the same one.
func (a *Activities) factoryCall(ctx context.Context, in IssueRunInput, run StartRunResult, runner runnerv1.RunnerServiceClient, payload []byte) {
	var ev factoryCallEvent
	if err := json.Unmarshal(payload, &ev); err != nil || ev.RequestID == "" {
		a.Log.Warn("unusable factory-driver call", "step", run.StepRunID, "payload", string(payload))
		return
	}
	cctx, cancel := context.WithTimeout(ctx, factoryCallTimeout)
	result, err := a.runFactoryTool(cctx, in, run, runner, ev)
	cancel()
	req := &runnerv1.ToolResultRequest{RequestId: ev.RequestID, Result: result}
	if err != nil {
		req.Result, req.Error = "", err.Error()
	}
	if _, err := runner.ToolResult(ctx, req); err != nil && status.Code(err) != codes.NotFound {
		// The runner no longer waits when the call timed out or the session ended.
		a.Log.Warn("answer factory-driver call", "step", run.StepRunID, "request", ev.RequestID, "error", err)
	}
}

// runFactoryTool resolves the session's scope and runs the tool. The verify
// server's tools (M20, D249) come through the same relay and are answered from
// the session's Verify run instead.
func (a *Activities) runFactoryTool(ctx context.Context, in IssueRunInput, run StartRunResult, rc runnerv1.RunnerServiceClient, ev factoryCallEvent) (string, error) {
	if isVerifyTool(ev.Tool) {
		return a.runVerifyTool(ctx, run, rc, ev)
	}
	if a.FactoryDriver == nil {
		return "", errors.New("this factory does not serve the factory-driver tools")
	}
	scope, err := a.factoryScope(ctx, in, run)
	if err != nil {
		a.Log.Warn("scope of a factory-driver call", "step", run.StepRunID, "error", err)
		return "", errors.New("the session's project could not be read; try again")
	}
	return a.FactoryDriver.Call(ctx, scope, ev.Tool, ev.Arguments)
}

// factoryScope is the project and release of the session: a release agent's
// session belongs to its release, whose project it is; a Verify session to its
// Verify run's project, and to no release, even one that triggered the run;
// any other to its issue's project.
func (a *Activities) factoryScope(ctx context.Context, in IssueRunInput, run StartRunResult) (FactoryScope, error) {
	scope := FactoryScope{By: agentName(run)}
	if run.VerifyRunID != "" {
		vr, err := a.verifyRun(ctx, run)
		if err != nil {
			return FactoryScope{}, err
		}
		scope.ProjectID = vr.ProjectID
		return scope, nil
	}
	if run.ReleaseID != "" {
		id, err := uuid.Parse(run.ReleaseID)
		if err != nil {
			return FactoryScope{}, err
		}
		rel, err := a.Store.GetRelease(ctx, id)
		if err != nil {
			return FactoryScope{}, err
		}
		scope.ProjectID, scope.ReleaseID = rel.ProjectID, &id
		return scope, nil
	}
	is, err := a.Store.GetIssue(ctx, uuidOf(in.IssueID))
	if errors.Is(err, store.ErrNotFound) {
		return FactoryScope{}, errors.New("the session belongs to no release or issue")
	}
	if err != nil {
		return FactoryScope{}, err
	}
	scope.ProjectID = is.ProjectID
	return scope, nil
}
