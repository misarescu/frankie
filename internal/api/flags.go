package api

import (
	"net/http"
	"time"

	"github.com/misarescu/frankie/internal/domain"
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
	out := flagsJSON{Enabled: p.FlagsEnabled, Flags: make([]flagJSON, len(rows))}
	for i, f := range rows {
		out.Flags[i] = flagJSON{Key: string(f.Key), IssueKey: f.IssueKey, IssueTitle: f.IssueTitle, State: string(f.State),
			Percentage: f.Percentage, AtFullSince: f.AtFullSince, HeldReason: f.HeldReason, CleanupIssueKey: f.CleanupIssueKey, CleanupIssueRef: f.CleanupIssueRef, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt}
	}
	writeJSON(w, out)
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
