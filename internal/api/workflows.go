package api

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/configedit"
	"github.com/misarescu/frankie/internal/store"
)

// The workflow and role editor (M14, D169). A member changes a project's
// workflows and roles here; saving opens a change request that runs through the
// project's gates, a person's approval and the merge queue.

// maxWorkflowBody bounds an editor request: a handful of files of at most 64 KiB, JSON escaped.
const maxWorkflowBody = 2 << 20

// workflowsJSON is GET /api/projects/{project}/workflows: what runs resolve
// and what the editor offers to choose from.
type workflowsJSON struct {
	configedit.View
	Repository string `json:"repository"`
	// Primary is whether Repository is the project's primary.
	Primary bool `json:"primary"`
	// Harnesses, RoleTools and OutputContracts come from the config package, so
	// the page offers what the platform accepts and no list of its own.
	Harnesses       []config.HarnessInfo `json:"harnesses"`
	RoleTools       []string             `json:"role_tools"`
	OutputContracts []string             `json:"output_contracts"`
	// DefaultHarness is the harness a step runs when neither it nor its role names one.
	DefaultHarness string `json:"default_harness"`
}

// editorTarget finds the project and the repository whose `.factory/` the
// request reads or changes: the one named by the `repository` query parameter,
// which must be linked to the project (400 otherwise), or its primary. It
// answers the request itself and returns false when it cannot.
func (s *Server) editorTarget(w http.ResponseWriter, r *http.Request) (configedit.Target, bool) {
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return configedit.Target{}, false
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return configedit.Target{}, false
	}
	if s.Editor == nil {
		http.Error(w, "the workflow editor is not available: no git connection router", http.StatusServiceUnavailable)
		return configedit.Target{}, false
	}
	repos, err := s.Store.ListProjectRepos(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return configedit.Target{}, false
	}
	i := slices.IndexFunc(repos, func(r store.ProjectRepo) bool { return r.Primary })
	if i < 0 {
		http.Error(w, "the project has no repository", http.StatusConflict)
		return configedit.Target{}, false
	}
	if name := strings.TrimSpace(r.URL.Query().Get("repository")); name != "" {
		i = slices.IndexFunc(repos, func(r store.ProjectRepo) bool { return strings.EqualFold(r.FullName, name) })
		if i < 0 {
			http.Error(w, "the repository is not linked to the project", http.StatusBadRequest)
			return configedit.Target{}, false
		}
	}
	repo := repos[i]
	return configedit.Target{ProjectID: p.ID, Repo: repo.FullName, BaseBranch: repo.BaseBranch, Member: !repo.Primary}, true
}

// getWorkflows lists a project's effective workflows and roles at its base
// branch head, with their YAML and parsed form: GET /api/projects/{project}/workflows.
func (s *Server) getWorkflows(w http.ResponseWriter, r *http.Request) {
	t, ok := s.editorTarget(w, r)
	if !ok {
		return
	}
	v, err := s.Editor.View(r.Context(), t)
	if err != nil {
		s.Log.Warn("workflows view", "repository", t.Repo, "error", err)
		http.Error(w, "could not read the repository", http.StatusBadGateway)
		return
	}
	writeJSON(w, workflowsJSON{View: v, Repository: t.Repo, Primary: !t.Member, Harnesses: config.Harnesses(), RoleTools: config.RoleTools(),
		OutputContracts: config.OutputContracts(), DefaultHarness: config.DefaultHarness})
}

// decodeEditor reads a JSON request of the editor.
func decodeEditor(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWorkflowBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return false
	}
	return true
}

// validateWorkflows checks a proposed change without writing it: POST
// /api/projects/{project}/workflows/validate. The answer is always 200; what
// is wrong with the change is in its problems.
func (s *Server) validateWorkflows(w http.ResponseWriter, r *http.Request) {
	t, ok := s.editorTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Files []configedit.File `json:"files"`
		// The editor sends the same body it saves with.
		BaseSHA string `json:"base_sha"`
		Message string `json:"message"`
	}
	if !decodeEditor(w, r, &req) {
		return
	}
	res, err := s.Editor.Validate(r.Context(), t, req.Files)
	if err != nil {
		s.Log.Warn("workflows validate", "repository", t.Repo, "error", err)
		http.Error(w, "could not read the repository", http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}

// saveWorkflows writes a change to a branch and opens its change request: POST
// /api/projects/{project}/workflows/save. A member may; a viewer gets 403. The
// signed-in person is the issue's creator and the one who asked for it to
// start, which its Activity shows (D146, D169).
func (s *Server) saveWorkflows(w http.ResponseWriter, r *http.Request) {
	t, ok := s.editorTarget(w, r)
	if !ok {
		return
	}
	var req configedit.SaveRequest
	if !decodeEditor(w, r, &req) {
		return
	}
	by := actorName(r)
	saved, err := s.Editor.Save(r.Context(), t, by, req)
	var invalid *configedit.InvalidError
	switch {
	case errors.As(err, &invalid):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": strings.TrimPrefix(err.Error(), "configedit: "), "problems": invalid.Problems})
		return
	case errors.Is(err, configedit.ErrNoChange):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	case errors.Is(err, configedit.ErrStale):
		http.Error(w, err.Error()+": reload the page and make the change again", http.StatusConflict)
		return
	case err != nil:
		s.Log.Warn("workflows save", "repository", t.Repo, "by", by, "error", err)
		http.Error(w, "could not write the change to the repository", http.StatusBadGateway)
		return
	}
	s.Log.Info("config change saved", "project", r.PathValue("project"), "issue", saved.IssueKey, "change_request", saved.ChangeRequestURL, "by", by)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(saved)
}
