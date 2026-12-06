package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// CommentRequest is a step's report to post on the run's issue.
type CommentRequest struct {
	RunID     string
	StepRunID string
	Body      string // Markdown
}

// maxIssueComment bounds a comment: GitHub's limit is 65536 characters, and the
// footer follows the body.
const maxIssueComment = 60000

// CommentOnIssue posts a step's report on the issue's tracker issue (the
// issue.comment action, M21, D271), through the project's tracker: a git host's
// issue or a Jira or Linear connection's. The comment names the run, so a
// reader knows where it came from. A native issue has no tracker issue to post
// on; the report then stays on the run's stream and the step still succeeds.
//
// It is idempotent per step run: an event records the posting, and a retry that
// finds it posts nothing. A crash between the tracker taking the comment and
// that event can post it twice, which the tracker's own API gives no way to
// rule out.
func (a *Activities) CommentOnIssue(ctx context.Context, in IssueRunInput, req CommentRequest) error {
	runID, err1 := uuid.Parse(req.RunID)
	stepID, err2 := uuid.Parse(req.StepRunID)
	issueID, err3 := uuid.Parse(in.IssueID)
	if err := errors.Join(err1, err2, err3); err != nil {
		return temporal.NewNonRetryableApplicationError("bad id", "input", err)
	}
	if strings.TrimSpace(req.Body) == "" {
		return temporal.NewNonRetryableApplicationError("nothing to post", "input", errors.New("the report is empty"))
	}
	done, err := a.Store.HasStepRunEvent(ctx, stepID, domain.EventIssueComment)
	if err != nil || done {
		return err
	}
	is, err := a.Store.GetIssue(ctx, issueID)
	if err != nil {
		return err
	}
	event := map[string]any{"issue": is.Key}
	if is.SourceRef == "" {
		event["posted"], event["note"] = false, "the issue has no tracker issue; the report stays on the run"
	} else {
		tr, err := a.Trackers.ForProject(ctx, is.ProjectID)
		if err != nil {
			return err
		}
		body := req.Body
		if len(body) > maxIssueComment {
			body = strings.ToValidUTF8(body[:maxIssueComment], "") + "\n\n(The report is cut here; the run has the rest.)\n"
		}
		body += fmt.Sprintf("\n---\nPosted by Frankie from run %s of %s.\n", req.RunID, is.Key)
		if err := tr.Comment(ctx, is.SourceRef, body); err != nil {
			return fmt.Errorf("comment on %s: %w", is.SourceRef, err)
		}
		event["posted"], event["ref"] = true, is.SourceRef
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = a.Store.AppendEvent(ctx, store.NewEvent{RunID: &runID, StepRunID: &stepID, Ts: time.Now(),
		Type: domain.EventIssueComment, Payload: payload})
	return err
}
