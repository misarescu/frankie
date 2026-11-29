package snapshot

import (
	"context"
	"errors"
	"fmt"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

// PreviewCheck is what a preview check of a change request no run opened
// executes, fixed when it starts (invariant 4, D158). It is read from the
// base branch head, never from the change request's own branch, so a change
// cannot loosen the rules it is checked by.
type PreviewCheck struct {
	// Mode is config.PreviewChecksAuto or config.PreviewChecksHuman.
	Mode string `json:"mode"`
	// Stage is the project's preview stage.
	Stage config.Stage `json:"stage"`
	// BaseSHA is the base branch commit the configuration was read at.
	BaseSHA string `json:"baseSHA"`
	// CILogs bound what is read of failed CI checks' logs.
	CILogs domain.CILogLimits `json:"ciLogs,omitzero"`
}

// ResolvePreviewCheck reads the project's `.factory/config.yaml` at the head
// of baseBranch and says how it checks change requests no run opened (D151,
// D158). It returns false, and no error, when the project does not: it
// turned the checks off, or has no preview stage. A configuration the repo
// must fix is ErrInvalid; any other error is a failure to read, worth
// retrying. ds are the deployment's release drivers, which tell the preview
// stage from the release stages.
func ResolvePreviewCheck(ctx context.Context, r FileReader, repo, baseBranch string, ds config.StageDrivers) (PreviewCheck, bool, error) {
	rd, err := open(ctx, r, repo, baseBranch)
	if err != nil {
		return PreviewCheck{}, false, err
	}
	project, err := rd.project()
	if err != nil {
		return PreviewCheck{}, false, err
	}
	mode := project.PreviewChecksMode()
	if mode == config.PreviewChecksOff || len(project.Stages) == 0 {
		return PreviewCheck{}, false, nil
	}
	if ds == nil {
		return PreviewCheck{}, false, errors.New("snapshot: no release drivers were given to find the preview stage")
	}
	if err := config.ValidateStages(ctx, project.Stages, ds); err != nil {
		return PreviewCheck{}, false, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
	}
	stage, ok := config.PreviewStage(project.Stages, ds)
	if !ok {
		return PreviewCheck{}, false, nil
	}
	return PreviewCheck{Mode: mode, Stage: stage, BaseSHA: rd.sha, CILogs: project.Merge.CILogs}, true, nil
}
