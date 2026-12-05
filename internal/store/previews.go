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

// PreviewRemovedLimit is how many removed previews ListPreviews returns with
// the ones that exist.
const PreviewRemovedLimit = 20

// MaxPreviewsForIssue caps PreviewsForIssue.
const MaxPreviewsForIssue = 20

// PreviewDesired is the input of UpsertPreviewDesired: what a preview of one
// change request (or of the change requests of one run) should run (M20.1, D260).
type PreviewDesired struct {
	ProjectID    uuid.UUID
	Key          string
	AnchorRepo   string
	AnchorNumber int
	// RunID groups the change requests of one run into one preview; nil keeps the
	// run a preview already has.
	RunID *uuid.UUID
	// Desired are the heads to run, Entries the entry points (hosts and upstreams
	// already worked out).
	Desired []domain.PreviewHead
	Entries []domain.PreviewEntry
	// PushedAt is when the heads were pushed (now when zero); the preview expires
	// TTL later unless it was already to live longer.
	PushedAt time.Time
	TTL      time.Duration
}

// PreviewUpdate is what TransitionPreview records with the move. Deployed and
// DriverState are left alone when nil; Error is always replaced (empty clears
// it); RemoveReason is left alone when empty.
type PreviewUpdate struct {
	Deployed     []domain.PreviewHead
	DriverState  json.RawMessage
	Error        string
	RemoveReason domain.PreviewRemoveReason
}

// UpsertPreviewDesired creates the preview of the anchor change request, queued,
// or replaces the desired heads and entry points of the one it has. LastPushAt
// and ExpiresAt move forward only when the desired heads changed, so a
// reconciler that repeats itself does not keep a preview alive. A preview being
// removed is returned as it is.
func (s *Store) UpsertPreviewDesired(ctx context.Context, in PreviewDesired) (domain.Preview, error) {
	switch {
	case in.ProjectID == uuid.Nil || in.AnchorRepo == "" || in.AnchorNumber < 1:
		return domain.Preview{}, errors.New("store: preview needs a project and an anchor change request")
	case !domain.ValidPreviewKey(in.Key):
		return domain.Preview{}, fmt.Errorf("store: preview key %q is not a DNS label", in.Key)
	case len(in.Desired) == 0:
		return domain.Preview{}, errors.New("store: preview needs at least one head to deploy")
	case in.TTL <= 0:
		return domain.Preview{}, errors.New("store: preview needs a ttl")
	}
	desired := slices.Clone(in.Desired)
	slices.SortFunc(desired, func(a, b domain.PreviewHead) int { return strings.Compare(a.Repo, b.Repo) })
	rawDesired, err := json.Marshal(desired)
	if err != nil {
		return domain.Preview{}, fmt.Errorf("store: marshal desired heads: %w", err)
	}
	rawEntries, err := json.Marshal(nonNil(in.Entries))
	if err != nil {
		return domain.Preview{}, fmt.Errorf("store: marshal preview entries: %w", err)
	}
	pushed := in.PushedAt
	if pushed.IsZero() {
		pushed = time.Now()
	}
	pushed = pushed.UTC()
	row, err := s.q.UpsertPreviewDesired(ctx, db.UpsertPreviewDesiredParams{ID: domain.NewID(), ProjectID: in.ProjectID, Key: in.Key,
		AnchorRepo: in.AnchorRepo, AnchorNumber: int32(in.AnchorNumber), RunID: in.RunID, Desired: rawDesired, Entries: rawEntries,
		PushedAt: pushed, ExpiresAt: pushed.Add(in.TTL)})
	if errors.Is(mapErr("", err), ErrNotFound) { // being removed: the update did not apply
		row, err = s.q.GetLivePreviewByAnchor(ctx, db.GetLivePreviewByAnchorParams{ProjectID: in.ProjectID, AnchorRepo: in.AnchorRepo, AnchorNumber: int32(in.AnchorNumber)})
	}
	if err != nil {
		return domain.Preview{}, mapErr("upsert preview", err)
	}
	return previewFromRow(row)
}

// GetPreview returns a preview by ID.
func (s *Store) GetPreview(ctx context.Context, id uuid.UUID) (domain.Preview, error) {
	row, err := s.q.GetPreview(ctx, id)
	if err != nil {
		return domain.Preview{}, mapErr("get preview", err)
	}
	return previewFromRow(row)
}

// GetPreviewByKey returns the preview that exists under the key, else the latest
// one that did.
func (s *Store) GetPreviewByKey(ctx context.Context, key string) (domain.Preview, error) {
	row, err := s.q.GetPreviewByKey(ctx, key)
	if err != nil {
		return domain.Preview{}, mapErr("get preview by key", err)
	}
	return previewFromRow(row)
}

// GetPreviewByHost returns the preview that exists and the entry point it
// serves on host (the preview proxy's lookup).
func (s *Store) GetPreviewByHost(ctx context.Context, host string) (domain.Preview, domain.PreviewEntry, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	row, err := s.q.GetPreviewByHost(ctx, host)
	if err != nil {
		return domain.Preview{}, domain.PreviewEntry{}, mapErr("get preview by host", err)
	}
	p, err := previewFromRow(row)
	if err != nil {
		return domain.Preview{}, domain.PreviewEntry{}, err
	}
	for _, e := range p.Entries {
		if e.Host == host {
			return p, e, nil
		}
	}
	return domain.Preview{}, domain.PreviewEntry{}, fmt.Errorf("store: get preview by host: %w", ErrNotFound)
}

// ListPreviews returns a project's previews that exist, oldest first, then with
// includeRemoved the latest PreviewRemovedLimit removed ones, newest first.
func (s *Store) ListPreviews(ctx context.Context, projectID uuid.UUID, includeRemoved bool) ([]domain.Preview, error) {
	rows, err := s.q.ListLivePreviews(ctx, projectID)
	if err != nil {
		return nil, mapErr("list previews", err)
	}
	if includeRemoved {
		removed, err := s.q.ListRemovedPreviews(ctx, db.ListRemovedPreviewsParams{ProjectID: projectID, MaxPreviews: PreviewRemovedLimit})
		if err != nil {
			return nil, mapErr("list removed previews", err)
		}
		rows = append(rows, removed...)
	}
	return previewsFromRows(rows)
}

// ListActivePreviews returns the previews of every project that are not
// removed, oldest first: what the reconciler keeps.
func (s *Store) ListActivePreviews(ctx context.Context) ([]domain.Preview, error) {
	rows, err := s.q.ListAllLivePreviews(ctx)
	if err != nil {
		return nil, mapErr("list active previews", err)
	}
	return previewsFromRows(rows)
}

// TransitionPreview moves a preview from one status to another, recording the
// update with it. It is a compare-and-set: when the preview is no longer in from
// it changes nothing and returns ErrConflict (ErrNotFound when it does not
// exist), so two actors cannot both take the same step. A move the status table
// (PreviewStatus.CanMoveTo) does not allow is refused.
func (s *Store) TransitionPreview(ctx context.Context, id uuid.UUID, from, to domain.PreviewStatus, u PreviewUpdate) (domain.Preview, error) {
	if !from.CanMoveTo(to) {
		return domain.Preview{}, fmt.Errorf("store: preview %s cannot move from %q to %q", id, from, to)
	}
	if u.RemoveReason != "" && !u.RemoveReason.Valid() {
		return domain.Preview{}, fmt.Errorf("store: preview %s: %q is not a removal reason", id, u.RemoveReason)
	}
	params := db.TransitionPreviewParams{ID: id, FromStatus: string(from), ToStatus: string(to), Error: u.Error, DriverState: nonEmptyJSON(u.DriverState)}
	if u.Deployed != nil {
		raw, err := json.Marshal(u.Deployed)
		if err != nil {
			return domain.Preview{}, fmt.Errorf("store: marshal deployed heads: %w", err)
		}
		params.Deployed = raw
	}
	if u.RemoveReason != "" {
		r := string(u.RemoveReason)
		params.RemoveReason = &r
	}
	row, err := s.q.TransitionPreview(ctx, params)
	if errors.Is(mapErr("", err), ErrNotFound) {
		cur, getErr := s.q.GetPreview(ctx, id)
		if getErr != nil {
			return domain.Preview{}, mapErr("transition preview", getErr)
		}
		return domain.Preview{}, fmt.Errorf("store: preview %s: %w: expected %s, found %s", id, ErrConflict, from, cur.Status)
	}
	if err != nil {
		return domain.Preview{}, mapErr("transition preview", err)
	}
	return previewFromRow(row)
}

// ExtendPreview moves the expiry of a preview to until, if that is later than
// it is now. A preview that is being removed or is removed is ErrConflict.
func (s *Store) ExtendPreview(ctx context.Context, id uuid.UUID, until time.Time) (domain.Preview, error) {
	row, err := s.q.ExtendPreview(ctx, db.ExtendPreviewParams{ID: id, Until: until.UTC()})
	if errors.Is(mapErr("", err), ErrNotFound) {
		cur, getErr := s.q.GetPreview(ctx, id)
		if getErr != nil {
			return domain.Preview{}, mapErr("extend preview", getErr)
		}
		return domain.Preview{}, fmt.Errorf("store: preview %s: %w: it is %s", id, ErrConflict, cur.Status)
	}
	if err != nil {
		return domain.Preview{}, mapErr("extend preview", err)
	}
	return previewFromRow(row)
}

// PreviewsForIssue returns the previews of an issue's change requests, for the
// issue page: those a change request of the issue anchors and those of the
// issue's runs, the ones that exist first, at most MaxPreviewsForIssue.
func (s *Store) PreviewsForIssue(ctx context.Context, issueID uuid.UUID) ([]domain.Preview, error) {
	rows, err := s.q.ListPreviewsForIssue(ctx, db.ListPreviewsForIssueParams{IssueID: issueID, MaxPreviews: MaxPreviewsForIssue})
	if err != nil {
		return nil, mapErr("list previews for issue", err)
	}
	return previewsFromRows(rows)
}

func previewsFromRows(rows []db.Preview) ([]domain.Preview, error) {
	out := make([]domain.Preview, len(rows))
	for i, r := range rows {
		p, err := previewFromRow(r)
		if err != nil {
			return nil, err
		}
		out[i] = p
	}
	return out, nil
}

func previewFromRow(r db.Preview) (domain.Preview, error) {
	p := domain.Preview{ID: r.ID, ProjectID: r.ProjectID, Key: r.Key, AnchorRepo: r.AnchorRepo, AnchorNumber: int(r.AnchorNumber), RunID: r.RunID,
		Status: domain.PreviewStatus(r.Status), DriverState: json.RawMessage(r.DriverState), Error: r.Error,
		LastPushAt: r.LastPushAt, ExpiresAt: r.ExpiresAt, QueuedAt: r.QueuedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, RemovedAt: r.RemovedAt}
	if r.RemoveReason != nil {
		p.RemoveReason = domain.PreviewRemoveReason(*r.RemoveReason)
	}
	for _, f := range []struct {
		name string
		raw  []byte
		into any
	}{{"desired", r.Desired, &p.Desired}, {"deployed", r.Deployed, &p.Deployed}, {"entries", r.Entries, &p.Entries}} {
		if err := json.Unmarshal(f.raw, f.into); err != nil {
			return domain.Preview{}, fmt.Errorf("store: preview %s: %s: %w", r.ID, f.name, err)
		}
	}
	return p, nil
}
