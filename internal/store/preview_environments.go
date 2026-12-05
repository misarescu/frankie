package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// ListOpenChangeRequestRuns returns the run of each open change request a run
// opened in repo, by change request number: the change requests of one run form
// one preview (M20.1, D262). A change request no run opened is not in it.
func (s *Store) ListOpenChangeRequestRuns(ctx context.Context, repo string) (map[int]uuid.UUID, error) {
	rows, err := s.q.ListOpenChangeRequestRuns(ctx, repo)
	if err != nil {
		return nil, mapErr("list open change request runs", err)
	}
	out := make(map[int]uuid.UUID, len(rows))
	for _, r := range rows {
		out[int(r.Number)] = r.RunID
	}
	return out, nil
}

// SetPreviewDriverState records what a driver returned for a preview without
// moving its status; a preview that is gone is ErrConflict.
func (s *Store) SetPreviewDriverState(ctx context.Context, id uuid.UUID, state json.RawMessage) (domain.Preview, error) {
	if !json.Valid(state) {
		return domain.Preview{}, errors.New("store: preview driver state is not JSON")
	}
	row, err := s.q.SetPreviewDriverState(ctx, db.SetPreviewDriverStateParams{ID: id, DriverState: state})
	if errors.Is(mapErr("", err), ErrNotFound) {
		if _, getErr := s.q.GetPreview(ctx, id); getErr != nil {
			return domain.Preview{}, mapErr("set preview driver state", getErr)
		}
		return domain.Preview{}, fmt.Errorf("store: preview %s: %w: it is removed", id, ErrConflict)
	}
	if err != nil {
		return domain.Preview{}, mapErr("set preview driver state", err)
	}
	return previewFromRow(row)
}
