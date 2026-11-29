package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// Feature flags and project settings (D154, D159).

type flagJSON struct {
	Key         string     `json:"key"`
	IssueKey    string     `json:"issue_key"`
	IssueTitle  string     `json:"issue_title"`
	State       string     `json:"state"`
	Percentage  int        `json:"percentage"`
	AtFullSince *time.Time `json:"at_full_since,omitempty"`
	HeldReason  string     `json:"held_reason,omitempty"`
	// CleanupIssueKey is the factory's issue that removes the flag once it
	// stayed at full (D163); CleanupIssueRef the provider's reference to it,
	// from the moment it is opened until intake has synced it.
	CleanupIssueKey string    `json:"cleanup_issue_key,omitempty"`
	CleanupIssueRef string    `json:"cleanup_issue_ref,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	// Steps are the rollout's steps, from the stage the flag was introduced at
	// (D161); NextStep is the index of the first one the flag has not reached,
	// len(Steps) once it is at full.
	Steps    []flagStepJSON `json:"steps"`
	NextStep int            `json:"next_step"`
	// Rolling: a rollout of the flag runs, waiting at Gate or moving the flag.
	Rolling bool `json:"rolling,omitempty"`
	// Gate is the human gate the rollout waits at, decided in the approvals inbox.
	Gate *flagGateJSON `json:"gate,omitempty"`
}

type flagStepJSON struct {
	Name       string `json:"name"`
	Percentage int    `json:"percentage,omitempty"`
	// Approval: a person approves the step before it moves the flag.
	Approval bool `json:"approval"`
}

type flagGateJSON struct {
	StepRunID uuid.UUID `json:"step_run_id"`
	RunID     uuid.UUID `json:"run_id"`
	// Step names the rollout step the gate asks about, e.g. percentage-25.
	Step      string    `json:"step"`
	ExpiresAt time.Time `json:"expires_at"`
}

type flagsJSON struct {
	// Enabled is whether the project turned flags on in its config.
	Enabled bool       `json:"enabled"`
	Flags   []flagJSON `json:"flags"`
}

// listFlags lists a project's flags: GET /api/projects/{project}/flags, the
// project by its key prefix.
func (s *Server) listFlags(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	rows, err := s.Store.ListProjectFlags(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	gates, err := s.Store.ListPendingFlagGates(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	rolling, err := s.Store.FlagsRolling(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := flagsJSON{Enabled: p.FlagsEnabled, Flags: make([]flagJSON, len(rows))}
	for i, f := range rows {
		steps, err := flagSteps(f.Flag)
		if err != nil {
			s.Log.Warn("a flag's rollout stage", "flag", f.Key, "error", err)
		}
		out.Flags[i] = flagJSON{Key: string(f.Key), IssueKey: f.IssueKey, IssueTitle: f.IssueTitle, State: string(f.State),
			Percentage: f.Percentage, AtFullSince: f.AtFullSince, HeldReason: f.HeldReason, CleanupIssueKey: f.CleanupIssueKey, CleanupIssueRef: f.CleanupIssueRef, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt,
			Steps: make([]flagStepJSON, len(steps)), NextStep: activities.NextFlagStep(steps, f.State, f.Percentage), Rolling: rolling[f.ID]}
		for n, st := range steps {
			out.Flags[i].Steps[n] = flagStepJSON{Name: st.Name, Percentage: st.Percentage, Approval: st.Approval()}
		}
		for _, g := range gates {
			if g.FlagKey == f.Key {
				out.Flags[i].Gate = &flagGateJSON{StepRunID: g.StepRunID, RunID: g.RunID, Step: g.Step, ExpiresAt: g.ExpiresAt}
				break
			}
		}
	}
	writeJSON(w, out)
}

// flagSteps are the rollout steps a flag kept from the stage it was introduced
// at; none when it has no stage.
func flagSteps(f domain.Flag) ([]config.RolloutStep, error) {
	st, _, err := activities.FlagStage(f)
	return st.Steps, err
}

// resumeFlagRollout starts a flag's rollout again, at the step after where the
// flag stands: POST /api/projects/{project}/flags/{key}/rollout. It resumes a
// flag whose rollout stopped at a rejected or timed-out step or a promotion
// that did not come to be served (held), and starts one a release's start
// missed (off). It is refused, 409, while a rollout runs and when the flag is
// at full already. A member may; the person is recorded on the rollout's run
// (D161, D146).
func (s *Server) resumeFlagRollout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	key, err := domain.ParseFlagKey(r.PathValue("key"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	flag, err := s.Store.GetFlag(ctx, p.ID, key)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such flag", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	stage, found, err := activities.FlagStage(flag)
	if err != nil || !found || flag.ReleaseID == nil {
		http.Error(w, "the flag has no rollout stage to resume", http.StatusConflict)
		return
	}
	next := activities.NextFlagStep(stage.Steps, flag.State, flag.Percentage)
	if next >= len(stage.Steps) {
		http.Error(w, "the flag is at full: its rollout is done", http.StatusConflict)
		return
	}
	rolling, err := s.Store.FlagsRolling(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if rolling[flag.ID] {
		http.Error(w, "a rollout of the flag is running", http.StatusConflict)
		return
	}
	if s.Rollouts == nil {
		http.Error(w, "workflows are not running", http.StatusServiceUnavailable)
		return
	}
	rel, err := s.Store.GetRelease(ctx, *flag.ReleaseID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	by := actorName(r)
	err = s.Rollouts.StartFlagRollout(ctx, activities.FlagRolloutInput{FlagID: flag.ID.String(), Project: p.KeyPrefix, Key: key, Repo: rel.Repo,
		Stage: stage, From: next, By: by})
	switch {
	case errors.Is(err, activities.ErrRolloutRunning):
		http.Error(w, "a rollout of the flag is running", http.StatusConflict)
		return
	case err != nil:
		s.Log.Warn("start flag rollout", "project", p.Name, "flag", key, "error", err)
		http.Error(w, "could not reach the rollout's workflow", http.StatusBadGateway)
		return
	}
	s.Log.Info("flag rollout resumed", "project", p.Name, "flag", key, "from", stage.Steps[next].Name, "by", by)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"from": next, "step": stage.Steps[next].Name})
}

type settingChangeJSON struct {
	Setting string    `json:"setting"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

type projectSettingsJSON struct {
	FlagsEnabled    bool `json:"flagsEnabled"`
	FlagCleanupDays int  `json:"flagCleanupDays"`
	// Changes are the latest changes made in the UI, newest first (D154).
	Changes []settingChangeJSON `json:"changes"`
}

func (s *Server) projectSettings(r *http.Request, p domain.Project) (projectSettingsJSON, error) {
	changes, err := s.Store.ListProjectSettingChanges(r.Context(), p.ID)
	if err != nil {
		return projectSettingsJSON{}, err
	}
	out := projectSettingsJSON{FlagsEnabled: p.FlagsEnabled, FlagCleanupDays: p.FlagCleanupDays, Changes: make([]settingChangeJSON, len(changes))}
	for i, c := range changes {
		out.Changes[i] = settingChangeJSON{Setting: c.Setting, From: c.OldValue, To: c.NewValue, By: c.ChangedBy, At: c.CreatedAt}
	}
	return out, nil
}

// getProjectSettings returns a project's settings: GET /api/projects/{project}/settings.
func (s *Server) getProjectSettings(w http.ResponseWriter, r *http.Request) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	out, err := s.projectSettings(r, p)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, out)
}

type projectSettingsRequest struct {
	FlagCleanupDays *int `json:"flagCleanupDays"`
}

// putProjectSettings changes a project's settings: PUT /api/projects/{project}/settings.
// A member may; the change is recorded with the signed-in person (D154, D146).
func (s *Server) putProjectSettings(w http.ResponseWriter, r *http.Request) {
	var req projectSettingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.FlagCleanupDays == nil {
		http.Error(w, "flagCleanupDays is required", http.StatusBadRequest)
		return
	}
	if d := *req.FlagCleanupDays; d < 0 || d > domain.MaxFlagCleanupDays {
		http.Error(w, "flagCleanupDays must be between 0 and 365", http.StatusBadRequest)
		return
	}
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	by := actorName(r)
	if p, err = s.Store.SetFlagCleanupDays(r.Context(), p.ID, *req.FlagCleanupDays, by); err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project settings changed", "project", p.Name, "flag_cleanup_days", p.FlagCleanupDays, "by", by)
	out, err := s.projectSettings(r, p)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, out)
}
