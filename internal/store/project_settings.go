package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// SettingFlagCleanupDays names the flag cleanup setting in a change record.
const SettingFlagCleanupDays = "flag_cleanup_days"

// maxSettingChangesListed bounds the changes a settings page lists.
const maxSettingChangesListed = 20

// SetProjectFlagsEnabled records the project's flags.enabled setting, as
// intake read it from the repo (D159).
func (s *Store) SetProjectFlagsEnabled(ctx context.Context, id uuid.UUID, enabled bool) error {
	return mapErr("set project flags enabled", s.q.SetProjectFlagsEnabled(ctx, db.SetProjectFlagsEnabledParams{ID: id, FlagsEnabled: enabled}))
}

// SetFlagCleanupDays sets how many days a flag stays at full before its
// cleanup issue opens (D154), and records who changed it. Setting the value it
// already has records nothing. It returns the project as it is afterwards.
func (s *Store) SetFlagCleanupDays(ctx context.Context, projectID uuid.UUID, days int, by string) (domain.Project, error) {
	switch {
	case strings.TrimSpace(by) == "":
		return domain.Project{}, errors.New("store: set flag cleanup days: empty actor")
	case days < 0 || days > domain.MaxFlagCleanupDays:
		return domain.Project{}, fmt.Errorf("store: set flag cleanup days: %d is not between 0 and %d", days, domain.MaxFlagCleanupDays)
	}
	var out domain.Project
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.LockProjectRow(ctx, projectID)
		if err != nil {
			return mapErr("lock project", err)
		}
		out = projectFromRow(cur)
		if int(cur.FlagCleanupDays) == days {
			return nil
		}
		if err := q.SetProjectFlagCleanupDays(ctx, db.SetProjectFlagCleanupDaysParams{ID: projectID, FlagCleanupDays: int32(days)}); err != nil {
			return mapErr("set flag cleanup days", err)
		}
		out.FlagCleanupDays = days
		_, err = q.CreateProjectSettingChange(ctx, db.CreateProjectSettingChangeParams{ID: domain.NewID(), ProjectID: projectID,
			Setting: SettingFlagCleanupDays, OldValue: strconv.Itoa(int(cur.FlagCleanupDays)), NewValue: strconv.Itoa(days), ChangedBy: by})
		return mapErr("record setting change", err)
	})
	return out, err
}

// ListProjectSettingChanges lists the latest changes to a project's settings,
// newest first.
func (s *Store) ListProjectSettingChanges(ctx context.Context, projectID uuid.UUID) ([]domain.ProjectSettingChange, error) {
	rows, err := s.q.ListProjectSettingChanges(ctx, db.ListProjectSettingChangesParams{ProjectID: projectID, MaxChanges: maxSettingChangesListed})
	if err != nil {
		return nil, mapErr("list project setting changes", err)
	}
	out := make([]domain.ProjectSettingChange, len(rows))
	for i, r := range rows {
		out[i] = domain.ProjectSettingChange{ID: r.ID, ProjectID: r.ProjectID, Setting: r.Setting, OldValue: r.OldValue, NewValue: r.NewValue,
			ChangedBy: r.ChangedBy, CreatedAt: r.CreatedAt}
	}
	return out, nil
}
