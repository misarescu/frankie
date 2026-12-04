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

// A project is visible only to its members, and what a member may do there is
// what their role there permits (D187, D188). A deployment administrator
// passes every check. A route declares one of three things: that any signed-in
// person may call it, that only an administrator may, or the permission it
// takes together with how to find the projects it acts on. guard resolves
// them and checks the caller's membership in each. A route whose locator finds
// no project (the thing asked about does not exist) goes through, and its
// handler answers 404. Permissions are read from Postgres on every request, so
// a role edit applies on the next one.

// located is what a locator found: the projects a request acts on.
type located struct {
	// all are projects the caller needs the permission in, every one.
	all []uuid.UUID
	// any are projects the caller needs it in at least one of: the projects
	// that link a preview check's repository, where each is as good as another.
	any []uuid.UUID
	// perm replaces the route's permission when set: a gate's decision takes
	// the permission its run's subject asks for.
	perm domain.Permission
	// ownerless is a thing that exists but belongs to no project (a preview
	// check's run whose repository no project links any more): only an
	// administrator may act on it.
	ownerless bool
}

func (l located) empty() bool { return len(l.all) == 0 && len(l.any) == 0 && !l.ownerless }

// errBadBody is a locator's answer to a body it cannot read: the guard refuses
// the request rather than let the handler read what the guard did not check.
var errBadBody = errors.New("invalid JSON body")

// projectLocator finds the projects a request acts on.
type projectLocator func(s *Server, r *http.Request) (located, error)

// access is what a route takes of the caller. The zero value takes only that
// the caller is signed in.
type access struct {
	// admin restricts the route to deployment administrators.
	admin bool
	// perm is the permission needed in the projects project finds.
	perm    domain.Permission
	project projectLocator
}

// requireAuth is guard for a route any signed-in person may call: their own
// account and tokens, catalogue reads (D146).
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return s.guard(access{}, next)
}

// requireAdmin is guard for a deployment administrator's route (D146, D187).
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.guard(access{admin: true}, next)
}

// requireProject is guard for a route that acts on projects: the caller needs
// perm in what locate finds (D187).
func (s *Server) requireProject(perm domain.Permission, locate projectLocator, next http.HandlerFunc) http.HandlerFunc {
	return s.guard(access{perm: perm, project: locate}, next)
}

// guard authenticates the request, enforces the CSRF Origin check on
// cookie-authenticated writes, and checks the caller's access.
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
		ctx := context.WithValue(r.Context(), actorContextKey{}, actor)
		r = r.WithContext(ctx)
		denied, err := s.denied(r, actor, a)
		if errors.Is(err, errBadBody) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if denied != "" {
			http.Error(w, denied, http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// denied says why the access is refused, or "" when the caller may proceed.
func (s *Server) denied(r *http.Request, actor *Actor, a access) (string, error) {
	if a.admin && !actor.User.Admin {
		return "administrator only", nil
	}
	if actor.PreviewService || actor.User.Admin {
		return "", nil
	}
	if a.project == nil {
		return "", nil
	}
	loc, err := a.project(s, r)
	if err != nil || loc.empty() {
		return "", err
	}
	if loc.ownerless {
		return "administrator only", nil
	}
	perm := a.perm
	if loc.perm != "" {
		perm = loc.perm
	}
	have, err := s.accessOf(r.Context(), actor)
	if err != nil {
		return "", err
	}
	for _, id := range loc.all {
		if !have[id].Permissions.Has(perm) {
			return s.refusal(r.Context(), perm, id), nil
		}
	}
	if len(loc.any) > 0 && !slicesAnyHas(have, loc.any, perm) {
		return s.refusal(r.Context(), perm, loc.any[0]), nil
	}
	return "", nil
}

func slicesAnyHas(have map[uuid.UUID]domain.ProjectAccess, ids []uuid.UUID, perm domain.Permission) bool {
	for _, id := range ids {
		if have[id].Permissions.Has(perm) {
			return true
		}
	}
	return false
}

// refusal is the 403 text: what the person lacks and in which project.
func (s *Server) refusal(ctx context.Context, perm domain.Permission, projectID uuid.UUID) string {
	where := projectID.String()
	if p, err := s.Store.GetProject(ctx, projectID); err == nil {
		where = p.KeyPrefix
	}
	return fmt.Sprintf("you do not have %q in %s", domain.PermissionLabel(perm), where)
}

// accessOf is the projects the person belongs to with their access there,
// read once per request.
func (s *Server) accessOf(ctx context.Context, actor *Actor) (map[uuid.UUID]domain.ProjectAccess, error) {
	if actor.access != nil {
		return actor.access, nil
	}
	list, err := s.Store.UserAccess(ctx, actor.User.ID)
	if err != nil {
		return nil, err
	}
	m := make(map[uuid.UUID]domain.ProjectAccess, len(list))
	for _, a := range list {
		m[a.ProjectID] = a
	}
	actor.access = m
	return m, nil
}

// can reports whether the caller holds perm in the project.
func (s *Server) can(ctx context.Context, actor *Actor, projectID uuid.UUID, perm domain.Permission) (bool, error) {
	if actor.PreviewService || actor.User.Admin {
		return true, nil
	}
	have, err := s.accessOf(ctx, actor)
	if err != nil {
		return false, err
	}
	return have[projectID].Permissions.Has(perm), nil
}

// visibleProjects is the projects the caller may see: all of them for an
// administrator and for a read open without sign-in in PreviewMode (D146),
// else the ones they belong to.
func (s *Server) visibleProjects(ctx context.Context) (all bool, ids map[uuid.UUID]bool, err error) {
	actor, ok := actorFromContext(ctx)
	if !ok || actor.PreviewService || actor.User.Admin {
		return true, nil, nil
	}
	have, err := s.accessOf(ctx, actor)
	if err != nil {
		return false, nil, err
	}
	ids = make(map[uuid.UUID]bool, len(have))
	for id, a := range have {
		if a.Permissions.Has(domain.PermViewProject) {
			ids[id] = true
		}
	}
	return false, ids, nil
}

// runOwner is the projects a run belongs to and the key prefix shown for it:
// the first, by prefix, when a preview check's repository is linked by several.
type runOwner struct {
	ids    []uuid.UUID
	prefix string
}

// runOwners finds the projects of runs in one read, for the lists that show a
// run's project and hide what the caller does not see (D187).
func (s *Server) runOwners(ctx context.Context, runIDs []uuid.UUID) (map[uuid.UUID]runOwner, error) {
	byRun, err := s.Store.RunProjects(ctx, runIDs...)
	if err != nil {
		return nil, err
	}
	projects, err := s.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	prefixes := make(map[uuid.UUID]string, len(projects))
	for _, p := range projects {
		prefixes[p.ID] = p.KeyPrefix
	}
	out := make(map[uuid.UUID]runOwner, len(byRun))
	for run, ids := range byRun {
		o := runOwner{ids: ids}
		for _, id := range ids {
			if p := prefixes[id]; o.prefix == "" || p < o.prefix {
				o.prefix = p
			}
		}
		out[run] = o
	}
	return out, nil
}

// idList is the visible projects as a slice, for a query.
func idList(ids map[uuid.UUID]bool) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	return out
}

// sees reports whether any of the projects is visible.
func sees(all bool, ids map[uuid.UUID]bool, projects ...uuid.UUID) bool {
	if all {
		return true
	}
	for _, id := range projects {
		if ids[id] {
			return true
		}
	}
	return false
}

// locateByPrefix finds the project the route's {project} names.
func locateByPrefix(s *Server, r *http.Request) (located, error) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil || !ok {
		return located{}, err
	}
	return located{all: []uuid.UUID{p.ID}}, nil
}

// locateByProjectQuery finds the project the request's ?project= names, by
// its name (the issues list).
func locateByProjectQuery(s *Server, r *http.Request) (located, error) {
	name := r.URL.Query().Get("project")
	if name == "" {
		return located{}, nil
	}
	p, err := s.Store.GetProjectByName(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	return located{all: []uuid.UUID{p.ID}}, nil
}

// locateByIssueKey finds the project of the route's {key} issue.
func locateByIssueKey(s *Server, r *http.Request) (located, error) {
	ids, err := s.issueKeyProjects(r.Context(), r.PathValue("key"))
	return located{all: ids}, err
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

// locateByRun finds the projects of the route's {id} run: an issue's, a
// release's or a flag rollout's project, or those that link a preview check's
// repository (D187).
func locateByRun(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	return s.runScope(r.Context(), id, "")
}

// locateByStepRun finds the projects of the route's {id} step run, for a step
// to steer or abort.
func locateByStepRun(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	step, err := s.Store.GetStepRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	return s.runScope(r.Context(), step.RunID, "")
}

// locateGate finds the projects of the human gate the route's {id} step run is,
// and the permission its decision takes: a release's or a flag rollout's gate
// needs gates.releases, any other (an issue's, a preview check's) gates.changes
// (D188).
func locateGate(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	step, err := s.Store.GetStepRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	run, err := s.Store.GetRun(r.Context(), step.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	perm := domain.PermDecideChanges
	if run.ReleaseID != uuid.Nil || run.FlagID != uuid.Nil {
		perm = domain.PermDecideReleases
	}
	return s.runScope(r.Context(), run.ID, perm)
}

// locateByQuestion finds the project of the route's {id} question.
func locateByQuestion(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	q, err := s.Store.GetQuestion(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	return s.runScope(r.Context(), q.RunID, "")
}

// locateByRelease finds the project of the route's {id} release.
func locateByRelease(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	rel, err := s.Store.GetRelease(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	return located{all: []uuid.UUID{rel.ProjectID}}, nil
}

// runScope is the projects a run belongs to (D187), with the permission its
// route takes when that differs from the route's own.
func (s *Server) runScope(ctx context.Context, runID uuid.UUID, perm domain.Permission) (located, error) {
	byRun, err := s.Store.RunProjects(ctx, runID)
	if err != nil {
		return located{}, err
	}
	if len(byRun[runID]) == 0 {
		// No project: either the run does not exist (the handler answers 404)
		// or no project owns it, which leaves it to an administrator.
		_, err := s.Store.GetRun(ctx, runID)
		if errors.Is(err, store.ErrNotFound) {
			return located{}, nil
		}
		return located{ownerless: err == nil}, err
	}
	return located{any: byRun[runID], perm: perm}, nil
}

// locateByBodyKeys finds the projects of the issue keys in the body's "keys",
// as POST /api/issues/start and stop take them: every project must allow the caller.
// The body is put back for the handler to read, and read here the way
// decodeJSON reads it, so the handler acts on the keys checked; a body that
// cannot be read is refused.
func locateByBodyKeys(s *Server, r *http.Request) (located, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxInterventionBody))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return located{}, errBadBody
	}
	var req struct {
		Keys []string `json:"keys"`
	}
	if json.NewDecoder(bytes.NewReader(raw)).Decode(&req) != nil || len(req.Keys) > maxStartKeys {
		return located{}, errBadBody
	}
	ids, err := s.issueKeyProjects(r.Context(), req.Keys...)
	return located{all: ids}, err
}
