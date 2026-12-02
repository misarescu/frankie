package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// MaxSpecBytes bounds an edited spec: GitHub rejects an issue body past 65536
// characters, and the same limit keeps Frankie's copy and the comment that
// carries it (D153) postable.
const MaxSpecBytes = 60000

// checkEdit validates an edit's text and author.
func checkEdit(spec, by string) error {
	switch {
	case strings.TrimSpace(by) == "":
		return errors.New("store: edit spec: empty editor")
	case strings.TrimSpace(spec) == "":
		return errors.New("store: edit spec: empty spec")
	case len(spec) > MaxSpecBytes:
		return fmt.Errorf("store: edit spec: longer than %d bytes", MaxSpecBytes)
	}
	return nil
}

func recordSpecEdit(ctx context.Context, q *db.Queries, issueID uuid.UUID, kind domain.SpecEditKind, by string) (uuid.UUID, error) {
	row, err := q.CreateIssueSpecEdit(ctx, db.CreateIssueSpecEditParams{ID: domain.NewID(), IssueID: issueID, Kind: string(kind), EditedBy: by})
	return row.ID, mapErr("record spec edit", err)
}

// NoteSpecEdit adds what else happened to an edit already recorded, e.g. that
// the comment on the provider issue failed (D153 (4)).
func (s *Store) NoteSpecEdit(ctx context.Context, editID uuid.UUID, note string) error {
	return mapErr("note spec edit", s.q.SetIssueSpecEditNote(ctx, db.SetIssueSpecEditNoteParams{ID: editID, Note: note}))
}

// EditDraftSource stores the text of a draft the provider now holds (D153 (1)):
// spec is the issue body as the provider returned it after the update, and
// sourceUpdatedAt its updated_at, so the next sync finds nothing to change. The
// edit is recorded with who made it. The issue must still be a draft.
func (s *Store) EditDraftSource(ctx context.Context, id uuid.UUID, spec string, sourceUpdatedAt time.Time, by string) (domain.Issue, error) {
	if err := checkEdit(spec, by); err != nil {
		return domain.Issue{}, err
	}
	var out domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.SetDraftSpecFromSource(ctx, db.SetDraftSpecFromSourceParams{ID: id, Spec: spec,
			FileHints: nonNil(domain.ExtractFileHints(spec)), FlagName: domain.ExtractFlag(spec), SourceUpdatedAt: &sourceUpdatedAt})
		if err = mapErr("set draft spec", err); errors.Is(err, ErrNotFound) {
			return fmt.Errorf("store: edit spec of %s: %w: it is no longer a draft", id, ErrConflict)
		} else if err != nil {
			return err
		}
		if row, err = syncIssueRepository(ctx, q, row); err != nil {
			return err
		}
		out = issueFromRow(row)
		_, err = recordSpecEdit(ctx, q, id, domain.SpecEditSource, by)
		return err
	})
	return out, err
}

// EditSpecProposal changes the spec of the refiner's proposal while it waits for
// approval (D153 (3)) and marks the proposal as edited by who changed it. The
// issue must be refining with a proposal: while the refiner still runs, the
// spec is locked.
func (s *Store) EditSpecProposal(ctx context.Context, id uuid.UUID, spec, by string) (domain.Issue, error) {
	if err := checkEdit(spec, by); err != nil {
		return domain.Issue{}, err
	}
	var out domain.Issue
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetIssue(ctx, id)
		if err != nil {
			return mapErr("get issue", err)
		}
		p := proposalFromRow(cur.SpecProposal)
		if domain.IssueStatus(cur.Status) != domain.IssueRefining || p == nil {
			return fmt.Errorf("store: edit spec of %s: %w: no refined spec is waiting for approval", cur.Key, ErrConflict)
		}
		p.Spec, p.EditedBy = spec, by
		raw, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("store: encode refined spec: %w", err)
		}
		row, err := q.EditSpecProposal(ctx, db.EditSpecProposalParams{ID: id, SpecProposal: raw})
		if err = mapErr("edit spec proposal", err); errors.Is(err, ErrNotFound) {
			return fmt.Errorf("store: edit spec of %s: %w: no refined spec is waiting for approval", cur.Key, ErrConflict)
		} else if err != nil {
			return err
		}
		out = issueFromRow(row)
		_, err = recordSpecEdit(ctx, q, id, domain.SpecEditProposal, by)
		return err
	})
	return out, err
}

// EditSpecCopy changes Frankie's own copy of an issue's spec (D153 (4)): a native
// draft's, or the copy of an issue that is ready or later, which no sync
// overwrites (D64). It is refused while a draft still follows its provider
// issue, while the refiner works, and while a run of the issue is active.
// It returns the recorded edit's ID, for NoteSpecEdit.
func (s *Store) EditSpecCopy(ctx context.Context, id uuid.UUID, spec, by string) (domain.Issue, uuid.UUID, error) {
	if err := checkEdit(spec, by); err != nil {
		return domain.Issue{}, uuid.Nil, err
	}
	var out domain.Issue
	var editID uuid.UUID
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.GetIssue(ctx, id)
		if err != nil {
			return mapErr("get issue", err)
		}
		status := domain.IssueStatus(cur.Status)
		switch {
		case status == domain.IssueRefining:
			return fmt.Errorf("store: edit spec of %s: %w: the refiner is working on it", cur.Key, ErrConflict)
		case status == domain.IssueDraft && cur.SourceRef != nil:
			return fmt.Errorf("store: edit spec of %s: %w: a draft follows its source issue", cur.Key, ErrConflict)
		}
		active, err := q.CountActiveRunsOfIssue(ctx, &id)
		if err != nil {
			return mapErr("count active runs", err)
		}
		if active > 0 || status == domain.IssueRunning || status == domain.IssueAwaitingHuman {
			return fmt.Errorf("store: edit spec of %s: %w: a run of it is active", cur.Key, ErrConflict)
		}
		hints := slices.Clone(cur.FileHints)
		for _, h := range domain.ExtractFileHints(spec) {
			if !slices.Contains(hints, h) {
				hints = append(hints, h)
			}
		}
		row, err := q.SetIssueSpecCopy(ctx, db.SetIssueSpecCopyParams{ID: id, Spec: spec, FileHints: nonNil(hints), FlagName: domain.ExtractFlag(spec), Status: cur.Status})
		if err = mapErr("set spec copy", err); errors.Is(err, ErrNotFound) {
			return fmt.Errorf("store: edit spec of %s: %w: it changed meanwhile", cur.Key, ErrConflict)
		} else if err != nil {
			return err
		}
		if row, err = syncIssueRepository(ctx, q, row); err != nil {
			return err
		}
		out = issueFromRow(row)
		editID, err = recordSpecEdit(ctx, q, id, domain.SpecEditCopy, by)
		return err
	})
	return out, editID, err
}

// CountActiveRuns is how many runs of the issue itself are pending or running.
func (s *Store) CountActiveRuns(ctx context.Context, issueID uuid.UUID) (int, error) {
	n, err := s.q.CountActiveRunsOfIssue(ctx, &issueID)
	return int(n), mapErr("count active runs", err)
}

// ListSpecEdits lists an issue's in-page spec edits, oldest first, for its
// Activity (D153).
func (s *Store) ListSpecEdits(ctx context.Context, issueID uuid.UUID) ([]domain.SpecEdit, error) {
	rows, err := s.q.ListIssueSpecEdits(ctx, issueID)
	if err != nil {
		return nil, mapErr("list spec edits", err)
	}
	out := make([]domain.SpecEdit, len(rows))
	for i, r := range rows {
		out[i] = domain.SpecEdit{ID: r.ID, IssueID: r.IssueID, Kind: domain.SpecEditKind(r.Kind), EditedBy: r.EditedBy, Note: r.Note, CreatedAt: r.CreatedAt}
	}
	return out, nil
}
