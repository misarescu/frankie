// Package verifymap writes the issues that make and keep a project's Verify
// feature map (M20, D217, D251): a verify-map issue asks an agent to write
// `.factory/verify/` for the first time, a verify-maintain issue to bring it up
// to date with the code. Both run built-in workflows chosen by their label, and
// both go through the normal change-request path, with the human gate the
// protected `.factory/` path forces.
package verifymap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
)

// Kind is which of the two issues to write.
type Kind string

// The two issues.
const (
	KindMap      Kind = "map"
	KindMaintain Kind = "maintain"
)

// Label is the label of the issues of the kind, which selects their workflow.
func (k Kind) Label() string {
	if k == KindMaintain {
		return domain.LabelVerifyMaintain
	}
	return domain.LabelVerifyMap
}

// Title is the title of the issue of the kind.
func (k Kind) Title() string {
	if k == KindMaintain {
		return "Update the Verify feature map"
	}
	return "Write the Verify feature map"
}

// ErrOpen reports that an issue of the kind is already open: the wrapped text
// names it.
var ErrOpen = errors.New("an issue for the feature map is already open")

// Issues is what the service reads and does with the project's issues;
// *store.Store satisfies it.
type Issues interface {
	ListProjectIssues(ctx context.Context, projectID uuid.UUID) ([]store.IssueSummary, error)
	MarkDraftsReady(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error)
	RequestIssueStart(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error)
}

// Writer writes an issue to the project's tracker; *issuewrite.Writer
// satisfies it.
type Writer interface {
	Write(ctx context.Context, req issuewrite.Request) (issuewrite.Result, error)
}

// Service writes the issues.
type Service struct {
	Issues Issues
	Writer Writer
}

// Open writes the issue of the kind through the project's tracker, makes it
// ready and asks the scheduler to start it (D62), so the run follows its
// concurrency limit like any other. It fails with ErrOpen when an issue of the
// kind is open. When the issue was written but could not be made ready or
// started, it returns the issue with the error, so the caller can name it.
func (s *Service) Open(ctx context.Context, projectID uuid.UUID, kind Kind, by string) (domain.Issue, error) {
	existing, err := s.open(ctx, projectID, kind)
	if err != nil {
		return domain.Issue{}, err
	}
	if existing != nil {
		return *existing, fmt.Errorf("%w: %s", ErrOpen, existing.Key)
	}
	res, err := s.Writer.Write(ctx, issuewrite.Request{ProjectID: projectID, Type: domain.IssueTask, Title: kind.Title(), Body: Body(kind),
		Labels: []string{domain.LabelNoFlag, kind.Label()}, CreatedBy: by})
	if err != nil {
		return domain.Issue{}, err
	}
	ready, err := s.Issues.MarkDraftsReady(ctx, []uuid.UUID{res.Issue.ID}, by)
	if err != nil || len(ready) == 0 {
		return res.Issue, fmt.Errorf("make %s ready: %w", res.Issue.Key, errors.Join(err, errors.New("it is no longer a draft")))
	}
	if _, err := s.Issues.RequestIssueStart(ctx, []uuid.UUID{ready[0].ID}, by); err != nil {
		return ready[0], fmt.Errorf("start %s: %w", ready[0].Key, err)
	}
	return ready[0], nil
}

// open is the project's open issue of the kind, or nil. An issue is open until
// it merged, failed or was canceled.
func (s *Service) open(ctx context.Context, projectID uuid.UUID, kind Kind) (*domain.Issue, error) {
	issues, err := s.Issues.ListProjectIssues(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("verifymap: list the project's issues: %w", err)
	}
	for _, is := range issues {
		if !slices.ContainsFunc(is.Labels, func(l string) bool { return strings.EqualFold(l, kind.Label()) }) {
			continue
		}
		switch is.Status {
		case domain.IssueMerged, domain.IssueReleased, domain.IssueDone, domain.IssueFailed, domain.IssueCanceled:
		default:
			i := is.Issue
			return &i, nil
		}
	}
	return nil, nil
}

// Body is the text of the issue of the kind, which the mapper reads as its
// task.
func Body(kind Kind) string {
	var b strings.Builder
	if kind == KindMaintain {
		fmt.Fprintf(&b, "Bring the project's Verify feature map in `%s/` up to date with its code.\n\n", config.VerifyMapDir)
		b.WriteString("Read the current map, then the whole code of the project's repositories, and compare them: do not look only at what changed recently, because the map can be out of step for other reasons (a flag state that changed, a credential that was added, a map that was wrong from the start). Add the features that are missing, rewrite the journeys that no longer match what a user sees, remove what no longer exists, and keep what is still true. If everything matches, say so and change nothing.\n\n")
	} else {
		fmt.Fprintf(&b, "Write the project's Verify feature map in `%s/`: a `README.md` and one file per feature under `features/`.\n\n", config.VerifyMapDir)
		b.WriteString("A verifier agent reads the map before it uses the deployed application like a person and reports what is wrong with it, so the map says what the application is, how to reach it and sign in, which environment variables hold the credentials (never their values), which data is safe to change, and, per feature, why it matters and its journeys as numbered steps with expected results. Read the code to find the features and write what a user really sees.\n\n")
	}
	b.WriteString("## What happens next\n\n")
	b.WriteString("- An agent writes the files on this issue's branch.\n")
	b.WriteString("- A Verify run on that branch walks one journey of the map against the project's first on-demand target. If it cannot follow the map, the map goes back to the agent with what the verifier saw.\n")
	fmt.Fprintf(&b, "- The change request opens and waits for a person to approve it (`%s/` is under `.factory/`, a protected path), then the merge queue merges it.\n\n", config.VerifyMapDir)
	b.WriteString("Opened by Frankie from the project's Verify page or its maintenance schedule. The project needs a target that allows runs on demand in `verify.targets` of `.factory/config.yaml`, and credentials for it under Settings, for the proof run to pass.\n")
	return b.String()
}
