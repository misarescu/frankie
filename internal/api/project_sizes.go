package api

import (
	"cmp"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store"
)

// sizeWindow is how far back the usage behind a suggested size reaches (M21,
// D276); with at most the last 30 steps of a role.
const sizeWindow = 30 * 24 * time.Hour

// roleNameRE is what a role's name may be, as config.ParseRole asks of it.
var roleNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// roleSizeJSON is one role's row of a project's sizes (M21, D276).
type roleSizeJSON struct {
	Role string `json:"role"`
	// Current is the size the project sets; nil when the role gets the chart's.
	Current *sizing.Size `json:"current"`
	// Suggested is what recent steps of the role call for; nil without enough.
	Suggested *sizing.Size `json:"suggested"`
	// Samples is how many recent finished steps of the role were measured.
	Samples   int        `json:"samples"`
	UpdatedBy string     `json:"updatedBy,omitempty"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
}

type roleSizesJSON struct {
	// Cap is the platform's podResources.max; empty strings when there is none.
	Cap        sizeCapJSON    `json:"cap"`
	MinSamples int            `json:"minSamples"`
	Roles      []roleSizeJSON `json:"roles"`
}

type sizeCapJSON struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

func (s *Server) sizeCap() sizeCapJSON {
	var c sizeCapJSON
	if !s.PodMax.CPU.IsZero() {
		c.CPU = s.PodMax.CPU.String()
	}
	if !s.PodMax.Memory.IsZero() {
		c.Memory = s.PodMax.Memory.String()
	}
	return c
}

// getRoleSizes lists the sizes a project sets per role beside what recent runs
// suggest: GET /api/projects/{project}/sizes (M21, D276).
func (s *Server) getRoleSizes(w http.ResponseWriter, r *http.Request) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	set, err := s.Store.ListRoleSizes(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	usage, err := s.Store.RoleUsage(r.Context(), p.ID, time.Now().Add(-sizeWindow))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	rows := map[string]*roleSizeJSON{}
	for _, c := range set {
		size, at := c.Size, c.UpdatedAt
		rows[c.Role] = &roleSizeJSON{Role: c.Role, Current: &size, UpdatedBy: c.UpdatedBy, UpdatedAt: &at}
	}
	for role, samples := range usage {
		row := rows[role]
		if row == nil {
			row = &roleSizeJSON{Role: role}
			rows[role] = row
		}
		row.Samples = sizing.Count(samples)
		if sug, ok := sizing.Suggest(samples, s.PodMax); ok {
			row.Suggested = &sug
		}
	}
	out := roleSizesJSON{Cap: s.sizeCap(), MinSamples: sizing.MinSamples, Roles: make([]roleSizeJSON, 0, len(rows))}
	for _, row := range rows {
		out.Roles = append(out.Roles, *row)
	}
	slices.SortFunc(out.Roles, func(a, b roleSizeJSON) int { return cmp.Compare(a.Role, b.Role) })
	writeJSON(w, out)
}

// putRoleSize sets a role's size: PUT /api/projects/{project}/sizes/{role}. The
// size must parse, its request be at most its limit and both limit and memory
// at most the platform's cap (M21, D276); it is recorded with the signed-in
// person.
func (s *Server) putRoleSize(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if !roleNameRE.MatchString(role) {
		http.Error(w, "role must be lowercase letters, digits and dashes", http.StatusBadRequest)
		return
	}
	var size sizing.Size
	if !decodeJSON(w, r, &size) {
		return
	}
	if _, err := size.Parse(s.PodMax); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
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
	if err := s.Store.SetRoleSize(r.Context(), p.ID, role, size, by); err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project role size set", "project", p.Name, "role", role, "by", by)
	s.getRoleSizes(w, r)
}

// deleteRoleSize takes a role back to the chart's size:
// DELETE /api/projects/{project}/sizes/{role}.
func (s *Server) deleteRoleSize(w http.ResponseWriter, r *http.Request) {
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
	switch err := s.Store.ClearRoleSize(r.Context(), p.ID, r.PathValue("role"), by); {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "the project sets no size for this role", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("project role size cleared", "project", p.Name, "role", r.PathValue("role"), "by", by)
	s.getRoleSizes(w, r)
}
