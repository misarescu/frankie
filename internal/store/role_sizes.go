package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store/db"
)

// SettingPodSizePrefix starts the name of a role's size in a setting change
// record: "pod_size.coder" (M21, D276).
const SettingPodSizePrefix = "pod_size."

// RoleSize is the size a project sets for a role's agent steps.
type RoleSize struct {
	Role      string
	Size      sizing.Size
	UpdatedBy string
	UpdatedAt time.Time
}

func roleSizeFromRow(r db.ProjectRoleSize) RoleSize {
	return RoleSize{Role: r.Role, Size: sizing.Size{CPURequest: r.CpuRequest, CPULimit: r.CpuLimit, Memory: r.Memory}, UpdatedBy: r.UpdatedBy, UpdatedAt: r.UpdatedAt}
}

// sizeText is a size as a change record shows it; empty for none.
func sizeText(s sizing.Size) string {
	return fmt.Sprintf("cpu %s/%s, memory %s", s.CPURequest, s.CPULimit, s.Memory)
}

// ListRoleSizes lists the sizes a project sets, by role.
func (s *Store) ListRoleSizes(ctx context.Context, projectID uuid.UUID) ([]RoleSize, error) {
	rows, err := s.q.ListProjectRoleSizes(ctx, projectID)
	if err != nil {
		return nil, mapErr("list role sizes", err)
	}
	out := make([]RoleSize, len(rows))
	for i, r := range rows {
		out[i] = roleSizeFromRow(r)
	}
	return out, nil
}

// RoleSizesForIssue are the sizes of the project the issue is in, by role, as a
// run of the issue snapshots them (invariant 4).
func (s *Store) RoleSizesForIssue(ctx context.Context, issueID uuid.UUID) (map[string]sizing.Size, error) {
	rows, err := s.q.ListRoleSizesForIssue(ctx, issueID)
	if err != nil {
		return nil, mapErr("list role sizes for issue", err)
	}
	out := make(map[string]sizing.Size, len(rows))
	for _, r := range rows {
		out[r.Role] = roleSizeFromRow(r).Size
	}
	return out, nil
}

// SetRoleSize sets a role's size in the project and records who changed it in
// the project's setting changes; the same size again records nothing. The
// caller has checked it against the platform's cap.
func (s *Store) SetRoleSize(ctx context.Context, projectID uuid.UUID, role string, size sizing.Size, by string) error {
	switch {
	case strings.TrimSpace(by) == "":
		return errors.New("store: set role size: empty actor")
	case strings.TrimSpace(role) == "":
		return errors.New("store: set role size: empty role")
	}
	return s.changeRoleSize(ctx, projectID, role, &size, by)
}

// ClearRoleSize removes a role's size, so its steps use the chart's again. It
// reports ErrNotFound when the project sets none.
func (s *Store) ClearRoleSize(ctx context.Context, projectID uuid.UUID, role, by string) error {
	if strings.TrimSpace(by) == "" {
		return errors.New("store: clear role size: empty actor")
	}
	return s.changeRoleSize(ctx, projectID, role, nil, by)
}

func (s *Store) changeRoleSize(ctx context.Context, projectID uuid.UUID, role string, size *sizing.Size, by string) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockProjectRow(ctx, projectID); err != nil {
			return mapErr("lock project", err)
		}
		var oldText, newText string
		cur, err := q.GetProjectRoleSize(ctx, db.GetProjectRoleSizeParams{ProjectID: projectID, Role: role})
		had := err == nil
		switch {
		case err == nil:
			oldText = sizeText(roleSizeFromRow(cur).Size)
		case !errors.Is(mapErr("get role size", err), ErrNotFound):
			return mapErr("get role size", err)
		}
		if size == nil {
			if !had {
				return ErrNotFound
			}
			if err := q.DeleteProjectRoleSize(ctx, db.DeleteProjectRoleSizeParams{ProjectID: projectID, Role: role}); err != nil {
				return mapErr("delete role size", err)
			}
		} else {
			if had && roleSizeFromRow(cur).Size == *size {
				return nil
			}
			newText = sizeText(*size)
			if err := q.UpsertProjectRoleSize(ctx, db.UpsertProjectRoleSizeParams{ProjectID: projectID, Role: role,
				CpuRequest: size.CPURequest, CpuLimit: size.CPULimit, Memory: size.Memory, UpdatedBy: by}); err != nil {
				return mapErr("set role size", err)
			}
		}
		_, err = q.CreateProjectSettingChange(ctx, db.CreateProjectSettingChangeParams{ID: domain.NewID(), ProjectID: projectID,
			Setting: SettingPodSizePrefix + role, OldValue: oldText, NewValue: newText, ChangedBy: by})
		return mapErr("record setting change", err)
	})
}

// RoleUsage is what a project's recent finished agent steps of each role used:
// at most the last 30 of each, since the time (D276).
func (s *Store) RoleUsage(ctx context.Context, projectID uuid.UUID, since time.Time) (map[string][]sizing.Sample, error) {
	rows, err := s.q.ListRoleUsageSamples(ctx, db.ListRoleUsageSamplesParams{ProjectID: projectID, Since: &since})
	if err != nil {
		return nil, mapErr("list role usage", err)
	}
	out := map[string][]sizing.Sample{}
	for _, r := range rows {
		out[r.Role] = append(out[r.Role], sizing.Sample{PeakMemoryBytes: r.PeakMemoryBytes, CPUSeconds: r.CpuSeconds,
			PeakMillicores: int(r.PeakCpuMillicores), Duration: r.FinishedAt.Sub(r.StartedAt)})
	}
	return out, nil
}
