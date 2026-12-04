// Package issuewrite is the one way Frankie writes an issue (D174): to the git
// host of the project's primary repository, and at once into the store by
// source_ref, so the key exists before the next sync. A person writing from the
// board, the planner and an agent's open-issue tool all go through Writer.Write.
package issuewrite

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// ErrNoSourceRef reports a parent or blocker that has no issue on the source to
// point at (an issue Frankie made for itself).
var ErrNoSourceRef = errors.New("the issue has no source issue")

// ErrOtherScope reports a parent or blocker outside the tracker's scope: the
// primary repository on a git host.
var ErrOtherScope = errors.New("the issue is in another scope of the tracker")

// Recorder keeps the written issue; *store.Store satisfies it.
type Recorder interface {
	CheckNewIssue(ctx context.Context, projectID uuid.UUID, typ domain.IssueType, parentID *uuid.UUID, blockedBy []uuid.UUID) error
	RecordWrittenIssue(ctx context.Context, in store.WrittenIssue) (domain.Issue, bool, error)
}

// Writer writes issues to each project's tracker (D230). Label is the intake label every written issue carries,
// so the sync takes it in; empty writes none (intake is off).
type Writer struct {
	Trackers tracker.Resolver
	Store    Recorder
	Label    string
}

// Request is an issue to write. Nothing written starts by itself (D62): the
// issue is a draft until someone asks for it to start.
type Request struct {
	ProjectID uuid.UUID
	// Repository is the repository the issue's change is made in, when it is
	// not left to the project (D189): the issue's text then ends with the
	// `Repo: <owner/name>` line intake and the store read back. It must be one
	// the project links. Empty writes no line.
	Repository string
	Type       domain.IssueType
	Title      string
	Body       string
	Labels     []string
	// Parent and BlockedBy are issues of the project that have a source issue.
	Parent    *domain.Issue
	BlockedBy []domain.Issue
	// BlockModes says how the issue waits for the blockers that are not plain
	// ones (D198), by the blocker's ID. The source is told of every blocker the
	// same way; only the store keeps the mode.
	BlockModes map[uuid.UUID]domain.DependencyMode
	// AcceptanceCriteria and FileHints are kept with the issue as Frankie's own
	// copy; the tracker holds neither. The file hints add to the paths the text
	// names.
	AcceptanceCriteria []string
	FileHints          []string
	// CreatedBy is who the issue is attributed to: the person's name, or the
	// agent's.
	CreatedBy string
	// Plan names the item of an epic's plan this issue is written for (D178);
	// the store records it with the issue.
	Plan *store.PlanTag
	// Origin is the agent request the issue answers (D177), recorded with the
	// issue; nil for an issue a person or the planner writes.
	Origin *store.AgentOrigin
}

// Result is a written issue. Warning is set when the source took the issue but
// refused its parent or blockers: the issue is kept without them, as the source
// now has it, and the person can link it there.
type Result struct {
	Issue   domain.Issue
	Warning string
}

// Write checks the relations against the project's tracker, writes the issue to it, and records what the source reports. Every check that can fail runs
// before the source is written, so a refusal leaves nothing behind.
func (w *Writer) Write(ctx context.Context, req Request) (Result, error) {
	tr, err := w.Trackers.ForProject(ctx, req.ProjectID)
	if err != nil {
		return Result{}, fmt.Errorf("issuewrite: %w", err)
	}
	in, err := w.newIssue(ctx, tr, req)
	if err != nil {
		return Result{}, err
	}
	var parentID *uuid.UUID
	if req.Parent != nil {
		parentID = &req.Parent.ID
	}
	blockerIDs := make([]uuid.UUID, len(req.BlockedBy))
	for i, b := range req.BlockedBy {
		blockerIDs[i] = b.ID
	}
	if err := w.Store.CheckNewIssue(ctx, req.ProjectID, req.Type, parentID, blockerIDs); err != nil {
		return Result{}, fmt.Errorf("issuewrite: %w", err)
	}

	created, err := tr.CreateIssue(ctx, in)
	var res Result
	var partial *domain.PartialIssueError
	switch {
	case errors.As(err, &partial):
		created, res.Warning = partial.Issue, partial.Error()
		parentID, blockerIDs = nil, nil // the source does not have them
	case err != nil:
		return Result{}, fmt.Errorf("issuewrite: write %s: %w", tr.Scope(), err)
	}

	labels := created.Labels
	if len(labels) == 0 {
		labels = in.WithTypeLabel()
	}
	// A tracker that numbers its own issues gives this one its key (D231).
	number := 0
	if tr.Capabilities().OwnKeys {
		number = created.Number
	}
	written := store.WrittenIssue{
		NewIssue: store.NewIssue{ProjectID: req.ProjectID, ParentID: parentID, Type: req.Type, Title: cmpOr(created.Title, req.Title),
			Spec: created.Body, SourceRef: created.Ref, Number: number, Labels: labels, CreatedBy: req.CreatedBy,
			AcceptanceCriteria: req.AcceptanceCriteria, FileHints: mergeHints(domain.ExtractFileHints(created.Body), req.FileHints)},
		BlockedBy: blockerIDs, BlockModes: req.BlockModes, SourceUpdatedAt: created.UpdatedAt, Plan: req.Plan, Origin: req.Origin,
	}
	res.Issue, _, err = w.Store.RecordWrittenIssue(ctx, written)
	if err != nil {
		return Result{}, fmt.Errorf("issuewrite: %s was written to the source but not recorded; the next sync takes it in: %w", created.Ref, err)
	}
	return res, nil
}

// newIssue is the issue as the source is asked to write it.
func (w *Writer) newIssue(ctx context.Context, tr tracker.Tracker, req Request) (domain.NewExternalIssue, error) {
	in := domain.NewExternalIssue{Title: strings.TrimSpace(req.Title), Body: domain.WithRepoLine(req.Body, req.Repository), Type: req.Type, Labels: slices.Clone(req.Labels)}
	if !req.Type.Valid() {
		return in, fmt.Errorf("issuewrite: unknown issue type %q", req.Type)
	}
	if strings.TrimSpace(req.CreatedBy) == "" {
		return in, errors.New("issuewrite: an issue needs the person or agent who wrote it")
	}
	if w.Label != "" && !slices.ContainsFunc(in.Labels, func(l string) bool { return strings.EqualFold(l, w.Label) }) {
		in.Labels = append(in.Labels, w.Label)
	}
	if req.Parent != nil {
		if !domain.ValidParent(req.Type, req.Parent.Type) {
			return in, fmt.Errorf("issuewrite: %w: a %s cannot sit under a %s (%s)", domain.ErrInvalidParent, req.Type, req.Parent.Type, req.Parent.Key)
		}
		if req.Parent.SourceRef == "" {
			return in, fmt.Errorf("issuewrite: parent %s: %w", req.Parent.Key, ErrNoSourceRef)
		}
		if err := inScope(ctx, tr, req.Parent); err != nil {
			return in, err
		}
		in.ParentRef = req.Parent.SourceRef
	}
	for _, b := range req.BlockedBy {
		if b.SourceRef == "" {
			return in, fmt.Errorf("issuewrite: blocker %s: %w", b.Key, ErrNoSourceRef)
		}
		if err := inScope(ctx, tr, &b); err != nil {
			return in, err
		}
		if !slices.Contains(in.BlockedBy, b.SourceRef) {
			in.BlockedBy = append(in.BlockedBy, b.SourceRef)
		}
	}
	return in, in.Validate()
}

// inScope checks a related issue lives in the tracker's scope: intake only
// follows relations inside it (D60). The tracker says where the issue is.
func inScope(ctx context.Context, tr tracker.Tracker, is *domain.Issue) error {
	ext, err := tr.Get(ctx, is.SourceRef)
	switch {
	case errors.Is(err, domain.ErrExternalIssueGone):
		return fmt.Errorf("issuewrite: %w: %s is gone from %s", ErrOtherScope, is.Key, tr.Scope())
	case err != nil:
		return fmt.Errorf("issuewrite: read %s: %w", is.Key, err)
	case !strings.EqualFold(ext.Scope, tr.Scope()):
		return fmt.Errorf("issuewrite: %w: %s is not an issue of %s", ErrOtherScope, is.Key, tr.Scope())
	}
	return nil
}

// mergeHints is the paths the text names followed by the ones the writer adds.
func mergeHints(fromText, added []string) []string {
	out := slices.Clone(fromText)
	for _, h := range added {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
