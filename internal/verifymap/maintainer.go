package verifymap

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
)

// By names the maintenance in the issues it writes.
const By = "Frankie (verify maintenance)"

// Files reads a file of a repository at a ref.
type Files interface {
	FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error)
}

// Maintainer writes the verify-maintain issue when the maintenance schedule
// of a project comes due (D251); the schedule poller calls it. A project with
// no map yet gets none (a person asks for one from the Verify page), and one
// with a maintenance issue still open gets no second.
type Maintainer struct {
	Files   Files
	Service *Service
}

// Maintain writes the issue, if the project has a map and none is open.
func (m *Maintainer) Maintain(ctx context.Context, projectID uuid.UUID, repo, baseBranch string) error {
	_, found, err := m.Files.FileAt(ctx, repo, config.VerifyMapDir+"/README.md", baseBranch)
	if err != nil || !found {
		return err
	}
	if _, err := m.Service.Open(ctx, projectID, KindMaintain, By); err != nil && !errors.Is(err, ErrOpen) {
		return fmt.Errorf("write the maintenance issue: %w", err)
	}
	return nil
}
