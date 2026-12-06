package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
)

// IssueWriter writes an issue to the project's git host and records it
// (D174); *issuewrite.Writer satisfies it.
type IssueWriter interface {
	Write(ctx context.Context, req issuewrite.Request) (issuewrite.Result, error)
}

// openIssueTimeout bounds one write, inside the runner's wait for the answer.
const openIssueTimeout = 60 * time.Second

// agentIssueOutcome is what an open-issue request came to: the issue it wrote
// (Key and URL), or Failure, the reason it wrote none, which the agent reads.
type agentIssueOutcome struct {
	Key, URL string
	Failure  string
	// Replay is set when an earlier handling of the same request wrote the
	// issue: the answer is the same and nothing new happened.
	Replay bool
	// Duplicate is set when the project already has an open issue an agent
	// proposed under the same title (D268): Key and URL are that issue, nothing
	// was written, and Failure says so for the agent.
	Duplicate bool
}

// agentIssueRequest is the payload of the runner's open_issue event.
type agentIssueRequest struct {
	RequestID string `json:"request_id"`
	domain.AgentIssueRequest
}

// openIssue handles an open_issue event of an agent's session (D177): it writes
// the follow-up issue to the git host at once, as a draft that never starts by
// itself (D62), answers the runner with the new issue's key, and records the
// outcome on the step's transcript. The runner holds no credential for the
// host, so the write is the control plane's. A request seen twice (a retried
// activity resuming its stream) answers with the issue it wrote the first time.
func (a *Activities) openIssue(ctx context.Context, in IssueRunInput, run StartRunResult, runner runnerv1.RunnerServiceClient, payload []byte) {
	var req agentIssueRequest
	if err := json.Unmarshal(payload, &req); err != nil || req.RequestID == "" {
		a.Log.Warn("unusable open-issue event", "step", run.StepRunID, "payload", string(payload))
		return
	}
	stepID, _ := uuid.Parse(run.StepRunID)
	runID, _ := uuid.Parse(run.RunID)
	wctx, cancel := context.WithTimeout(ctx, openIssueTimeout)
	out := a.writeAgentIssue(wctx, in, run, runID, stepID, req)
	cancel()
	if !out.Replay {
		ev := map[string]any{"request_id": req.RequestID, "title": req.Title, "type": req.Type}
		if out.Duplicate {
			ev["key"], ev["url"], ev["duplicate"] = out.Key, out.URL, true
		} else if out.Failure != "" {
			ev["error"] = out.Failure
		} else {
			ev["key"], ev["url"] = out.Key, out.URL
		}
		b, _ := json.Marshal(ev)
		if _, err := a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, StepRunID: &stepID, Ts: time.Now(), Type: domain.EventIssueOpened, Payload: b}); err != nil {
			a.Log.Warn("record opened issue", "step", run.StepRunID, "error", err)
		}
	}
	_, err := runner.IssueOpened(ctx, &runnerv1.IssueOpenedRequest{RequestId: req.RequestID, Key: out.Key, Url: out.URL, Error: out.Failure})
	// The runner no longer waits when the call timed out or the session ended;
	// the issue stays written either way.
	if err != nil && status.Code(err) != codes.NotFound {
		a.Log.Warn("answer open-issue request", "step", run.StepRunID, "request", req.RequestID, "error", err)
	}
}

// writeAgentIssue writes the request's issue, or says why it did not.
func (a *Activities) writeAgentIssue(ctx context.Context, in IssueRunInput, run StartRunResult, runID, stepID uuid.UUID, req agentIssueRequest) agentIssueOutcome {
	fail := func(format string, args ...any) agentIssueOutcome {
		return agentIssueOutcome{Failure: fmt.Sprintf(format, args...)}
	}
	if a.IssueWriter == nil {
		return fail("this factory cannot write issues")
	}
	if prev, ok, err := a.Store.AgentIssue(ctx, stepID, req.RequestID); err != nil {
		a.Log.Warn("read agent issue", "step", run.StepRunID, "error", err)
		return fail("the issue could not be checked against earlier requests; try again")
	} else if ok {
		return agentIssueOutcome{Key: prev.Key, URL: prev.SourceRef, Replay: true}
	}
	r := req.AgentIssueRequest
	r.Normalize()
	if err := r.Validate(); err != nil {
		return fail("%s", err)
	}
	current, err := a.Store.GetIssue(ctx, uuidOf(in.IssueID))
	if err != nil {
		a.Log.Warn("read issue of an open-issue request", "issue", in.IssueKey, "error", err)
		return fail("the issue this step works on could not be read; try again")
	}
	// D268: the same follow-up proposed again, by this run or another, is not
	// written twice; the agent is pointed at the issue that already holds it.
	if dup, ok, err := a.Store.OpenAgentProposal(ctx, current.ProjectID, r.Title); err != nil {
		a.Log.Warn("look for an earlier proposal", "step", run.StepRunID, "error", err)
		return fail("the issue could not be checked against earlier proposals; try again")
	} else if ok {
		a.Log.Info("agent proposal already exists", "issue", dup.Key, "from", in.IssueKey, "step", run.StepRunID)
		return agentIssueOutcome{Key: dup.Key, URL: dup.SourceRef, Duplicate: true,
			Failure: fmt.Sprintf("already proposed as %s (%s) with the same title; nothing was written. Do not open it again; mention %s in your final message if it matters.", dup.Key, dup.SourceRef, dup.Key)}
	}
	n, err := a.Store.CountAgentIssues(ctx, stepID)
	if err != nil {
		a.Log.Warn("count agent issues", "step", run.StepRunID, "error", err)
		return fail("the issue could not be checked against this step's limit; try again")
	}
	if n >= domain.MaxAgentIssuesPerStep {
		return fail("this step has opened %d issues already, which is its limit; mention the rest in your final message", n)
	}
	parent, err := a.agentIssueParent(ctx, r.Type, current)
	if err != nil {
		a.Log.Warn("read parent of an open-issue request", "issue", in.IssueKey, "error", err)
		return fail("the issue this step works on could not be read; try again")
	}
	wr := issuewrite.Request{ProjectID: current.ProjectID, Type: r.Type, Title: r.Title, Body: a.agentIssueBody(in, run, r.Body),
		Labels: []string{domain.AgentProposedLabel}, Parent: parent, CreatedBy: agentName(run),
		Origin: &store.AgentOrigin{StepRunID: stepID, RunID: runID, RequestID: req.RequestID}}
	res, err := a.IssueWriter.Write(ctx, wr)
	if err != nil && parent != nil && losesParent(err) {
		// The host keeps no such relation (GitLab) or the parent is not one it
		// can point at: the follow-up is worth more than its place in the tree.
		wr.Parent = nil
		res, err = a.IssueWriter.Write(ctx, wr)
	}
	if err != nil {
		a.Log.Warn("write agent issue", "issue", in.IssueKey, "repo", in.Repo, "error", err)
		return fail("the issue tracker refused the issue: %s", clip(strings.TrimPrefix(err.Error(), "issuewrite: "), 300))
	}
	a.Log.Info("agent opened an issue", "issue", res.Issue.Key, "from", in.IssueKey, "step", run.StepRunID)
	return agentIssueOutcome{Key: res.Issue.Key, URL: res.Issue.SourceRef}
}

// agentIssueParent is where a follow-up sits in the tree: beside the issue the
// step works on, under that issue's own parent, else nowhere. Never under the
// issue itself: with no levels (D214) any issue could hold it, but the issue
// the step runs is a leaf, and a child would turn it into a parent that waits
// for a draft nobody started. A follow-up is a proposal; placing it among its
// siblings is a convenience the person can undo.
func (a *Activities) agentIssueParent(ctx context.Context, typ domain.IssueType, current domain.Issue) (*domain.Issue, error) {
	if current.ParentID == nil {
		return nil, nil
	}
	p, err := a.Store.GetIssue(ctx, *current.ParentID)
	if err != nil {
		return nil, err
	}
	if domain.ValidParent(typ, p.Type) {
		return &p, nil
	}
	return nil, nil
}

// losesParent reports a refusal that writing the issue without its parent
// answers: nothing was written yet when these are returned (D174).
func losesParent(err error) bool {
	return errors.Is(err, domain.ErrIssueRelationUnsupported) || errors.Is(err, issuewrite.ErrNoSourceRef) || errors.Is(err, issuewrite.ErrOtherScope)
}

// agentIssueBody is the agent's text with a link back to the run and step that
// proposed it, so the person triaging it can see the context.
func (a *Activities) agentIssueBody(in IssueRunInput, run StartRunResult, body string) string {
	where := fmt.Sprintf("run %s, step %s", run.RunID, stepName(run))
	if base := strings.TrimRight(a.PublicURL, "/"); base != "" {
		where = fmt.Sprintf("[%s](%s/runs/%s?step=%s)", where, base, run.RunID, run.StepRunID)
	}
	return strings.TrimRight(body, "\n ") + fmt.Sprintf("\n\n---\nProposed by an agent while working on %s (%s). It is a draft; it does not start until a person asks for it.", in.IssueKey, where)
}

func stepName(run StartRunResult) string {
	if run.Step != nil && run.Step.StepID != "" {
		return run.Step.StepID
	}
	return run.StepRunID
}

// agentName is who an agent's issue is attributed to.
func agentName(run StartRunResult) string {
	if run.Step != nil && run.Step.Role != "" {
		return "agent:" + run.Step.Role
	}
	return "agent"
}

// uuidOf parses an id the workflow passed in; a bad one is the zero id, which
// no row has.
func uuidOf(id string) uuid.UUID {
	u, _ := uuid.Parse(id)
	return u
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
