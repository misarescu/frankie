package activities

import (
	"context"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// PreviewCheckUpdate moves a preview check to a status (D158); a status that
// ends the check also ends its run.
type PreviewCheckUpdate struct {
	CheckID string
	Status  domain.PreviewCheckStatus
	// Summary says why, and PreviewURL where the preview served the change
	// request; both may stay empty.
	Summary    string
	PreviewURL string
}

// RecordPreviewCheck records where a preview check stands and, when it ended,
// ends the run whose subject it is: succeeded when it passed, canceled when
// it was superseded or nobody decided in time, failed otherwise. The first
// outcome stands, so a retry reports what was recorded.
func (a *Activities) RecordPreviewCheck(ctx context.Context, up PreviewCheckUpdate) error {
	id, err := uuid.Parse(up.CheckID)
	if err != nil {
		return temporal.NewNonRetryableApplicationError("bad preview check id", "input", err)
	}
	if up.Status.Active() {
		_, err = a.Store.SetPreviewCheckStatus(ctx, id, up.Status, up.Summary, up.PreviewURL)
		return err
	}
	_, err = a.Store.EndPreviewCheck(ctx, id, up.Status, up.Summary, up.PreviewURL)
	return err
}
