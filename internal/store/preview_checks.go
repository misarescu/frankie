package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// NewPreviewCheck is the input for UpsertPreviewCheck: one head of a change
// request no run opened (D158).
type NewPreviewCheck struct {
	Repo               string
	Number             int
	ChangeRequestURL   string
	Title              string
	Branch             string
	BaseBranch         string
	HeadSHA            string
	TemporalWorkflowID string
}

// UpsertPreviewCheck records the check of one head of a change request, or
// returns the one already recorded, so a retried Activity stays idempotent.
func (s *Store) UpsertPreviewCheck(ctx context.Context, in NewPreviewCheck) (domain.PreviewCheck, error) {
	if in.Repo == "" || in.Number < 1 || in.ChangeRequestURL == "" || in.Branch == "" || in.BaseBranch == "" || in.HeadSHA == "" || in.TemporalWorkflowID == "" {
		return domain.PreviewCheck{}, errors.New("store: preview check needs repo, number, URL, branch, base branch, head and workflow")
	}
	row, err := s.q.UpsertPreviewCheck(ctx, db.UpsertPreviewCheckParams{ID: domain.NewID(), Repo: in.Repo, Number: int32(in.Number),
		ChangeRequestUrl: in.ChangeRequestURL, Title: in.Title, Branch: in.Branch, BaseBranch: in.BaseBranch, HeadSha: in.HeadSHA,
		TemporalWorkflowID: in.TemporalWorkflowID})
	if err != nil {
		return domain.PreviewCheck{}, mapErr("upsert preview check", err)
	}
	return previewCheckFromRow(row), nil
}

// GetPreviewCheck returns a preview check by ID.
func (s *Store) GetPreviewCheck(ctx context.Context, id uuid.UUID) (domain.PreviewCheck, error) {
	row, err := s.q.GetPreviewCheck(ctx, id)
	if err != nil {
		return domain.PreviewCheck{}, mapErr("get preview check", err)
	}
	return previewCheckFromRow(row), nil
}

// ListPreviewChecksForRepo returns the checks of repo's change requests,
// newest first.
func (s *Store) ListPreviewChecksForRepo(ctx context.Context, repo string, limit int) ([]domain.PreviewCheck, error) {
	rows, err := s.q.ListPreviewChecksForRepo(ctx, db.ListPreviewChecksForRepoParams{Repo: repo, MaxChecks: int32(min(max(limit, 1), 1000))})
	if err != nil {
		return nil, mapErr("list preview checks", err)
	}
	return previewChecksFromRows(rows), nil
}

// ListActivePreviewChecksForChangeRequest returns the checks of the change
// request that still run or wait, oldest first.
func (s *Store) ListActivePreviewChecksForChangeRequest(ctx context.Context, repo string, number int) ([]domain.PreviewCheck, error) {
	rows, err := s.q.ListActivePreviewChecksForChangeRequest(ctx, db.ListActivePreviewChecksForChangeRequestParams{Repo: repo, Number: int32(number)})
	if err != nil {
		return nil, mapErr("list active preview checks", err)
	}
	return previewChecksFromRows(rows), nil
}

// SetPreviewCheckStatus moves an active check to status, with why and where
// its preview served the change request when known; a check that ended keeps
// its first outcome, which is returned unchanged (so a retried Activity
// reports what was recorded).
func (s *Store) SetPreviewCheckStatus(ctx context.Context, id uuid.UUID, status domain.PreviewCheckStatus, summary, previewURL string) (domain.PreviewCheck, error) {
	if !status.Valid() {
		return domain.PreviewCheck{}, fmt.Errorf("store: preview check status %q is unknown", status)
	}
	row, err := s.q.SetPreviewCheckStatus(ctx, db.SetPreviewCheckStatusParams{ID: id, Status: string(status), Summary: summary, PreviewUrl: previewURL})
	if errors.Is(err, pgx.ErrNoRows) {
		return s.GetPreviewCheck(ctx, id)
	}
	if err != nil {
		return domain.PreviewCheck{}, mapErr("set preview check status", err)
	}
	return previewCheckFromRow(row), nil
}

// EndPreviewCheck records a check's last status (passed, failed, inconclusive,
// rejected or canceled) and ends the runs whose subject it is: succeeded when
// it passed, canceled when it was canceled, failed otherwise. The first
// outcome stands, so repeating it, or a later one, returns what was recorded.
func (s *Store) EndPreviewCheck(ctx context.Context, id uuid.UUID, status domain.PreviewCheckStatus, summary, previewURL string) (domain.PreviewCheck, error) {
	if status.Active() {
		return domain.PreviewCheck{}, fmt.Errorf("store: preview check status %q does not end a check", status)
	}
	check, err := s.SetPreviewCheckStatus(ctx, id, status, summary, previewURL)
	if err != nil {
		return domain.PreviewCheck{}, err
	}
	runs, err := s.ListPreviewCheckRuns(ctx, id)
	if err != nil {
		return domain.PreviewCheck{}, err
	}
	to := domain.ExecFailed
	switch check.Status {
	case domain.PreviewCheckPassed:
		to = domain.ExecSucceeded
	case domain.PreviewCheckCanceled:
		to = domain.ExecCanceled
	}
	for _, run := range runs {
		if run.Status.Terminal() {
			continue
		}
		if _, err := s.TransitionRun(ctx, run.ID, run.Status, to); err != nil {
			return domain.PreviewCheck{}, err
		}
	}
	return check, nil
}

// PreviewCheckRun returns the newest run of the check, creating it from in
// when the check has none. Concurrent calls for one check get the same run.
func (s *Store) PreviewCheckRun(ctx context.Context, in NewRun) (domain.Run, error) {
	if in.PreviewCheckID == uuid.Nil || subjects(in) != 1 {
		return domain.Run{}, errors.New("store: preview check run: needs a preview check and no other subject")
	}
	var run domain.Run
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockPreviewCheck(ctx, in.PreviewCheckID); err != nil {
			return mapErr("lock preview check", err)
		}
		rows, err := q.ListPreviewCheckRuns(ctx, &in.PreviewCheckID)
		if err != nil {
			return mapErr("list preview check runs", err)
		}
		if len(rows) > 0 {
			run, err = runFromRow(rows[0])
			return err
		}
		run, err = createRun(ctx, q, in)
		return err
	})
	return run, err
}

// ListPreviewCheckRuns returns the check's runs, newest first.
func (s *Store) ListPreviewCheckRuns(ctx context.Context, id uuid.UUID) ([]domain.Run, error) {
	rows, err := s.q.ListPreviewCheckRuns(ctx, &id)
	if err != nil {
		return nil, mapErr("list preview check runs", err)
	}
	out := make([]domain.Run, 0, len(rows))
	for _, r := range rows {
		run, err := runFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, nil
}

// ChangeRequestRecorded reports whether a run of an issue opened change
// request number of repo, in any state: those the poller leaves to the run's
// own preview gate (D158).
func (s *Store) ChangeRequestRecorded(ctx context.Context, repo string, number int) (bool, error) {
	ok, err := s.q.ChangeRequestRecorded(ctx, db.ChangeRequestRecordedParams{Repo: repo, Number: int32(number)})
	if err != nil {
		return false, mapErr("change request recorded", err)
	}
	return ok, nil
}

func previewChecksFromRows(rows []db.PreviewCheck) []domain.PreviewCheck {
	out := make([]domain.PreviewCheck, 0, len(rows))
	for _, r := range rows {
		out = append(out, previewCheckFromRow(r))
	}
	return out
}

func previewCheckFromRow(r db.PreviewCheck) domain.PreviewCheck {
	return domain.PreviewCheck{ID: r.ID, Repo: r.Repo, Number: int(r.Number), ChangeRequestURL: r.ChangeRequestUrl, Title: r.Title,
		Branch: r.Branch, BaseBranch: r.BaseBranch, HeadSHA: r.HeadSha, Status: domain.PreviewCheckStatus(r.Status), Summary: r.Summary,
		PreviewURL: r.PreviewUrl, TemporalWorkflowID: r.TemporalWorkflowID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, FinishedAt: r.FinishedAt}
}
