package store

import (
	"context"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/store/db"
)

// SetProjectPlanApproval records the project's planApproval setting, as intake
// read it from the repo: config.PlanApprovalRequired or config.PlanApprovalAuto
// (D273).
func (s *Store) SetProjectPlanApproval(ctx context.Context, id uuid.UUID, mode string) error {
	return mapErr("set project plan approval", s.q.SetProjectPlanApproval(ctx, db.SetProjectPlanApprovalParams{ID: id, PlanApproval: mode}))
}
