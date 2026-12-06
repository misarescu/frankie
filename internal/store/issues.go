package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// CreateProject inserts a project with a unique name and issue key prefix (D22).
func (s *Store) CreateProject(ctx context.Context, name, keyPrefix string) (domain.Project, error) {
	if name == "" {
		return domain.Project{}, errors.New("store: create project: empty name")
	}
	if !domain.ValidKeyPrefix(keyPrefix) {
		return domain.Project{}, fmt.Errorf("store: create project: invalid key prefix %q", keyPrefix)
	}
	row, err := s.q.CreateProject(ctx, db.CreateProjectParams{ID: domain.NewID(), Name: name, KeyPrefix: keyPrefix})
	if err != nil {
		return domain.Project{}, mapErr("create project", err)
	}
	return projectFromRow(row), nil
}

// GetProjectByName looks a project up by its unique name.
func (s *Store) GetProjectByName(ctx context.Context, name string) (domain.Project, error) {
	row, err := s.q.GetProjectByName(ctx, name)
	if err != nil {
		return domain.Project{}, mapErr("get project", err)
	}
	return projectFromRow(row), nil
}

// GetProject returns a project by ID.
func (s *Store) GetProject(ctx context.Context, id uuid.UUID) (domain.Project, error) {
	row, err := s.q.GetProject(ctx, id)
	if err != nil {
		return domain.Project{}, mapErr("get project", err)
	}
	return projectFromRow(row), nil
}

// NewIssue is the input for CreateIssue. Status defaults to draft.
type NewIssue struct {
	ProjectID          uuid.UUID
	ParentID           *uuid.UUID // optional; must be in the same project and fit domain.ValidParent
	Type               domain.IssueType
	Title              string
	Spec               string
	AcceptanceCriteria []string
	Status             domain.IssueStatus
	Priority           int
	SourceRef          string
	// Number, when positive, is the number the project's tracker gave the issue
	// and the key takes it (D231) instead of the next number the project
	// allocates; zero allocates. The number belongs to one issue of the project
	// (ErrConflict otherwise).
	Number    int
	Labels    []string
	CreatedBy string
	FileHints []string // paths the issue is expected to touch (D63)
	// FlagName is the issue's feature flag (D159); when empty, the first
	// `Flag: <key>` line of Spec names it. A bug has none.
	FlagName string
}

// CreateIssue inserts an issue with the project's next number and key. A SourceRef
// already synced into the project returns ErrConflict (and consumes no number).
func (s *Store) CreateIssue(ctx context.Context, in NewIssue) (domain.Issue, error) {
	var out domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := createIssue(ctx, q, in)
		out = issueFromRow(row)
		return err
	})
	if err != nil {
		return domain.Issue{}, err
	}
	return out, nil
}

// createIssue validates and inserts an issue inside the caller's transaction.
func createIssue(ctx context.Context, q *db.Queries, in NewIssue) (db.Issue, error) {
	if in.Status == "" {
		in.Status = domain.IssueDraft
	}
	switch {
	case !in.Type.Valid():
		return db.Issue{}, fmt.Errorf("store: create issue: unknown type %q", in.Type)
	case !in.Status.Valid():
		return db.Issue{}, fmt.Errorf("store: create issue: unknown status %q", in.Status)
	case in.Title == "":
		return db.Issue{}, errors.New("store: create issue: empty title")
	case in.CreatedBy == "":
		return db.Issue{}, errors.New("store: create issue: empty created_by")
	}
	if in.ParentID != nil {
		if err := checkParent(ctx, q, in.ProjectID, in.Type, *in.ParentID); err != nil {
			return db.Issue{}, fmt.Errorf("store: create issue: %w", err)
		}
	}
	number, prefix, err := issueNumber(ctx, q, in)
	if err != nil {
		return db.Issue{}, err
	}
	row, err := q.CreateIssue(ctx, db.CreateIssueParams{
		ID:                 domain.NewID(),
		ProjectID:          in.ProjectID,
		Number:             int32(number),
		Key:                domain.IssueKey(prefix, number),
		ParentID:           in.ParentID,
		Type:               string(in.Type),
		Title:              in.Title,
		Spec:               in.Spec,
		AcceptanceCriteria: nonNil(in.AcceptanceCriteria),
		Status:             string(in.Status),
		Priority:           int32(in.Priority),
		SourceRef:          nonEmpty(in.SourceRef),
		Labels:             nonNil(in.Labels),
		CreatedBy:          in.CreatedBy,
		FileHints:          nonNil(in.FileHints),
		FlagName:           domain.FlagFor(in.Type, cmp.Or(in.FlagName, domain.ExtractFlag(in.Spec))),
	})
	if err != nil {
		return db.Issue{}, mapErr("create issue", err)
	}
	return syncIssueRepository(ctx, q, row)
}

// issueNumber is the number and key prefix of a new issue: the tracker's number
// when it gave one (D231), moving the project's counter past it, else the next
// number the project allocates.
func issueNumber(ctx context.Context, q *db.Queries, in NewIssue) (int, string, error) {
	if in.Number > 0 {
		prefix, err := q.ReserveIssueNumber(ctx, db.ReserveIssueNumberParams{ID: in.ProjectID, Number: int32(in.Number)})
		if err != nil {
			return 0, "", mapErr("reserve issue number", err)
		}
		return in.Number, prefix, nil
	}
	alloc, err := q.AllocateIssueNumber(ctx, in.ProjectID)
	if err != nil {
		return 0, "", mapErr("allocate issue number", err)
	}
	return int(alloc.Number), alloc.KeyPrefix, nil
}

// GetIssueByKey returns an issue by its key, e.g. "frk-42".
func (s *Store) GetIssueByKey(ctx context.Context, key string) (domain.Issue, error) {
	row, err := s.q.GetIssueByKey(ctx, key)
	if err != nil {
		return domain.Issue{}, mapErr("get issue by key", err)
	}
	return issueFromRow(row), nil
}

// GetIssue returns an issue by ID.
func (s *Store) GetIssue(ctx context.Context, id uuid.UUID) (domain.Issue, error) {
	row, err := s.q.GetIssue(ctx, id)
	if err != nil {
		return domain.Issue{}, mapErr("get issue", err)
	}
	return issueFromRow(row), nil
}

// GetIssueBySourceRef returns the issue synced from an external reference.
func (s *Store) GetIssueBySourceRef(ctx context.Context, projectID uuid.UUID, sourceRef string) (domain.Issue, error) {
	row, err := s.q.GetIssueBySourceRef(ctx, db.GetIssueBySourceRefParams{ProjectID: projectID, SourceRef: &sourceRef})
	if err != nil {
		return domain.Issue{}, mapErr("get issue by source ref", err)
	}
	return issueFromRow(row), nil
}

// ListIssuesByStatus returns a project's issues in one status, highest priority first.
func (s *Store) ListIssuesByStatus(ctx context.Context, projectID uuid.UUID, status domain.IssueStatus) ([]domain.Issue, error) {
	rows, err := s.q.ListIssuesByStatus(ctx, db.ListIssuesByStatusParams{ProjectID: projectID, Status: string(status)})
	if err != nil {
		return nil, mapErr("list issues", err)
	}
	out := make([]domain.Issue, 0, len(rows))
	for _, r := range rows {
		out = append(out, issueFromRow(r))
	}
	return out, nil
}

// TransitionIssue moves an issue from one status to another and records a state_change event.
// It fails with domain.ErrInvalidTransition if the state machine forbids the move, and with
// ErrConflict if the issue is no longer in from. Repeating a transition that already happened
// returns the issue unchanged and no error, so retried Activities are idempotent.
func (s *Store) TransitionIssue(ctx context.Context, id uuid.UUID, from, to domain.IssueStatus) (domain.Issue, error) {
	if !domain.CanTransitionIssue(from, to) {
		return domain.Issue{}, fmt.Errorf("store: issue %s: %w: %s -> %s", id, domain.ErrInvalidTransition, from, to)
	}
	var out domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.TransitionIssue(ctx, db.TransitionIssueParams{ID: id, FromStatus: string(from), ToStatus: string(to)})
		if err != nil {
			return mapErr("transition issue", err)
		}
		out = issueFromRow(row)
		return appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: id, From: string(from), To: string(to)})
	})
	if errors.Is(err, ErrNotFound) {
		return s.resolveMissedIssueTransition(ctx, id, from, to)
	}
	return out, err
}

func (s *Store) resolveMissedIssueTransition(ctx context.Context, id uuid.UUID, from, to domain.IssueStatus) (domain.Issue, error) {
	current, err := s.GetIssue(ctx, id)
	if err != nil {
		return domain.Issue{}, err
	}
	if current.Status == to {
		return current, nil
	}
	return domain.Issue{}, fmt.Errorf("store: issue %s: %w: expected %s, found %s", id, ErrConflict, from, current.Status)
}

func projectFromRow(r db.Project) domain.Project {
	return domain.Project{ID: r.ID, Name: r.Name, KeyPrefix: r.KeyPrefix, SpecApproval: r.SpecApproval, AutoPlans: r.PlanApproval == "auto", TriageMode: r.TriageMode,
		FlagsEnabled: r.FlagsEnabled, FlagCleanupDays: int(r.FlagCleanupDays), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func issueFromRow(r db.Issue) domain.Issue {
	return domain.Issue{
		ID:                 r.ID,
		ProjectID:          r.ProjectID,
		Number:             int(r.Number),
		Key:                r.Key,
		ParentID:           r.ParentID,
		Type:               domain.IssueType(r.Type),
		Title:              r.Title,
		Spec:               r.Spec,
		AcceptanceCriteria: r.AcceptanceCriteria,
		Status:             domain.IssueStatus(r.Status),
		Priority:           int(r.Priority),
		SourceRef:          deref(r.SourceRef),
		Labels:             r.Labels,
		CreatedBy:          r.CreatedBy,
		StartRequestedAt:   r.StartRequestedAt,
		StartRequestedBy:   deref(r.StartRequestedBy),
		FileHints:          r.FileHints,
		ChangedPaths:       r.ChangedPaths,
		SpecApprovedAt:     r.SpecApprovedAt,
		SpecApprovedBy:     deref(r.SpecApprovedBy),
		SpecRejectedAt:     r.SpecRejectedAt,
		SpecFeedback:       r.SpecFeedback,
		FlagName:           r.FlagName,
		RepositoryID:       r.RepositoryID,
		Planned:            r.Planned,
		Triage:             triageFromRow(r.Triage),
		SpecProposal:       proposalFromRow(r.SpecProposal),
		PlanProposal:       planFromRow(r.PlanProposal),
		ClosedAt:           r.ClosedAt,
		ClosedBy:           deref(r.ClosedBy),
		CloseReason:        r.CloseReason,
		SourceClosedAt:     r.SourceClosedAt,
		SourceUpdatedAt:    r.SourceUpdatedAt,
		StoppedAt:          r.StoppedAt,
		StoppedBy:          deref(r.StoppedBy),
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
	}
}

// SyncIssueWaiting moves an issue whose run is going between running and
// awaiting_human, to match whether the run waits for a person: a pending human
// gate decision or an unanswered question (D91). An issue without a running
// run, or in another status (e.g. queued), keeps its status. It returns the
// issue as it is afterwards.
func (s *Store) SyncIssueWaiting(ctx context.Context, issueID uuid.UUID) (domain.Issue, error) {
	err := s.inTx(ctx, func(q *db.Queries) error {
		w, err := q.IssueWaitsForPerson(ctx, issueID)
		if err != nil {
			return mapErr("issue waits for person", err)
		}
		if !w.Running {
			return nil
		}
		from, to := domain.IssueAwaitingHuman, domain.IssueRunning
		if w.Waits {
			from, to = domain.IssueRunning, domain.IssueAwaitingHuman
		}
		_, err = q.TransitionIssue(ctx, db.TransitionIssueParams{ID: issueID, FromStatus: string(from), ToStatus: string(to)})
		if errors.Is(mapErr("", err), ErrNotFound) {
			return nil // already there, or in another status
		}
		if err != nil {
			return mapErr("transition issue", err)
		}
		return appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: issueID, From: string(from), To: string(to)})
	})
	if err != nil {
		return domain.Issue{}, err
	}
	return s.GetIssue(ctx, issueID)
}
