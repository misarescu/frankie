package activities

import (
	"context"
	"errors"
	"strings"

	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
)

// PreviewStatusRequest sets the frankie/preview commit status of a change
// request's head (D151, D158).
type PreviewStatusRequest struct {
	Repo        string
	SHA         string
	State       domain.CheckState // pending, success or failure
	Description string
	// RunID is the check's run, which the status links to when the web UI's
	// address is known; PreviewURL is the link otherwise.
	RunID      string
	PreviewURL string
}

// SetPreviewStatus sets the commit status on the provider, so branch
// protection can require it. A provider that cannot is not retried.
func (a *Activities) SetPreviewStatus(ctx context.Context, req PreviewStatusRequest) error {
	target := req.PreviewURL
	if base := strings.TrimRight(a.PublicURL, "/"); base != "" && req.RunID != "" {
		target = base + "/runs/" + req.RunID
	}
	err := a.GitHub.SetCommitStatus(ctx, req.Repo, req.SHA, domain.PreviewStatusContext, req.State, req.Description, target)
	if errors.Is(err, domain.ErrProviderUnsupported) {
		return temporal.NewNonRetryableApplicationError(err.Error(), "unsupported", err)
	}
	return err
}
