package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// A person's role in a project is their override there, else their deployment
// role (D173). A route declares the least role it takes and how to find the
// projects it acts on; guard resolves them and checks the effective role in
// each. A route that finds none (the thing asked about does not exist) is
// checked on the deployment role, and its handler answers 404.

// projectLocator names the projects a request acts on.
type projectLocator func(s *Server, r *http.Request) ([]uuid.UUID, error)

// access is what a route takes of the caller.
type access struct {
	min domain.Role
	// project finds the projects the route acts on; nil for a deployment-wide route.
	project projectLocator
	// deploymentAdmin lets a deployment admin through whatever their override.
	deploymentAdmin bool
}

// requireProject is requireAuth for a route that acts on a project (D173).
func (s *Server) requireProject(min domain.Role, locate projectLocator, next http.HandlerFunc) http.HandlerFunc {
	return s.guard(access{min: min, project: locate}, next)
}

// guard authenticates the request, enforces the CSRF Origin check on
// cookie-authenticated writes, and checks the caller's role against the access.
func (s *Server) guard(a access, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := s.authenticate(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="frankie"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if actor.ViaSession && isMutatingMethod(r.Method) && !s.validOrigin(r) {
			http.Error(w, "cross-origin write rejected", http.StatusForbidden)
			return
		}
		denied, err := s.deniedRole(r, actor, a)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if denied != "" {
			http.Error(w, fmt.Sprintf("role %s cannot perform this action", denied), http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), actorContextKey{}, actor)
		next(w, r.WithContext(ctx))
	}
}

// deniedRole is the role that falls short of the access, or "" when the
// caller may proceed.
func (s *Server) deniedRole(r *http.Request, actor *Actor, a access) (domain.Role, error) {
	deployment := actor.User.Role
	var denied domain.Role
	if !deployment.AtLeast(a.min) {
		denied = deployment
	}
	if a.project == nil || actor.PreviewService || (a.deploymentAdmin && deployment == domain.RoleAdmin) {
		return denied, nil
	}
	ids, err := a.project(s, r)
	if err != nil || len(ids) == 0 {
		return denied, err
	}
	for _, id := range ids {
		role, err := s.effectiveRole(r.Context(), actor.User, id)
		if err != nil {
			return "", err
		}
		if !role.AtLeast(a.min) {
			return role, nil
		}
	}
	return "", nil
}

// effectiveRole is the person's role in the project (D173).
func (s *Server) effectiveRole(ctx context.Context, u domain.User, projectID uuid.UUID) (domain.Role, error) {
	override, found, err := s.Store.ProjectMemberRole(ctx, projectID, u.ID)
	if err != nil {
		return "", err
	}
	if found {
		return override, nil
	}
	return u.Role, nil
}

// locateByPrefix finds the project the route's {project} names.
func locateByPrefix(s *Server, r *http.Request) ([]uuid.UUID, error) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil || !ok {
		return nil, err
	}
	return []uuid.UUID{p.ID}, nil
}

// locateByIssueKey finds the project of the route's {key} issue.
func locateByIssueKey(s *Server, r *http.Request) ([]uuid.UUID, error) {
	return s.issueKeyProjects(r.Context(), r.PathValue("key"))
}

func (s *Server) issueKeyProjects(ctx context.Context, keys ...string) ([]uuid.UUID, error) {
	var out []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, key := range keys {
		is, err := s.Store.GetIssueByKey(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !seen[is.ProjectID] {
			seen[is.ProjectID] = true
			out = append(out, is.ProjectID)
		}
	}
	return out, nil
}

// locateByStepRun finds the project of the route's {id} step run: a step to
// steer or abort, or the human gate that step run is.
func locateByStepRun(s *Server, r *http.Request) ([]uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return nil, nil
	}
	step, err := s.Store.GetStepRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.runProject(r.Context(), step.RunID)
}

// locateByQuestion finds the project of the route's {id} question.
func locateByQuestion(s *Server, r *http.Request) ([]uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return nil, nil
	}
	q, err := s.Store.GetQuestion(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.runProject(r.Context(), q.RunID)
}

// runProject is the project of a run's issue; none for a release's run.
func (s *Server) runProject(ctx context.Context, runID uuid.UUID) ([]uuid.UUID, error) {
	run, err := s.Store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && run.IssueID == uuid.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	is, err := s.Store.GetIssue(ctx, run.IssueID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []uuid.UUID{is.ProjectID}, nil
}

// locateByBodyKeys finds the projects of the issue keys in the body's "keys",
// as POST /api/issues/start takes them: every project must allow the caller.
// The body is put back for the handler to read.
func locateByBodyKeys(s *Server, r *http.Request) ([]uuid.UUID, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxInterventionBody))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return nil, nil
	}
	var req struct {
		Keys []string `json:"keys"`
	}
	if json.Unmarshal(raw, &req) != nil || len(req.Keys) > maxStartKeys {
		return nil, nil
	}
	return s.issueKeyProjects(r.Context(), req.Keys...)
}
