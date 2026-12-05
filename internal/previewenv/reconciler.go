// Package previewenv keeps a project's preview environments (M20.1, D219,
// D262): one per change request, or per run for the change requests of one run,
// created when it opens, redeployed on each head whose CI is green, removed on
// merge, close or when it has been idle for its stage's ttl, and queued beyond
// the stage's maxPreviews.
//
// The Reconciler only decides. Postgres holds each preview (the previews table,
// store.Preview*) and the PreviewEnvironment workflow does the driver's calls.
// It polls like the other loops of the control plane (D155), and wakes early
// when a change request or its CI changed on the provider.
package previewenv

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// DefaultInterval is how often the reconciler looks when no hint wakes it.
const DefaultInterval = 30 * time.Second

// Source reads change requests and commits from their providers.
type Source interface {
	ListOpenChangeRequests(ctx context.Context, repo string) ([]domain.OpenChangeRequest, error)
	ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error)
	CommitStatus(ctx context.Context, repo, sha string) (domain.CommitStatus, error)
	BranchHead(ctx context.Context, repo, branch string) (sha string, found bool, err error)
}

// Statuser sets a commit status on the provider.
type Statuser interface {
	SetCommitStatus(ctx context.Context, repo, sha, statusContext string, state domain.CheckState, description, targetURL string) error
}

// Starter runs the PreviewEnvironment workflow.
type Starter interface {
	// StartPreviewEnvironment starts the workflow; one already running under the
	// same ID is left as it is.
	StartPreviewEnvironment(ctx context.Context, workflowID string, in activities.PreviewEnvironmentInput) error
	// CancelPreviewEnvironment cancels a running workflow; none running is not
	// an error.
	CancelPreviewEnvironment(ctx context.Context, workflowID string) error
}

// Reconciler brings each project's preview environments to what its change
// requests ask for.
type Reconciler struct {
	Store   *store.Store
	Source  Source
	Files   snapshot.FileReader
	Drivers config.StageDrivers
	Starter Starter
	// Statuses, when set, gives a change request in a repository the preview
	// stage does not deploy a successful frankie/preview status that says so,
	// so a branch rule that requires the check still passes (D182).
	Statuses Statuser
	// Hints wakes the reconciler when a change request or its CI changed.
	Hints *hints.Bus
	// Domain is the control plane's previews domain; empty gives previews no
	// public host.
	Domain   string
	Interval time.Duration
	// ListRepos lists the repositories linked to projects, each project's in its
	// declared order; Store.ListLinkedProjectRepos when nil.
	ListRepos func(ctx context.Context) ([]store.ActiveProjectRepo, error)
	// OpenRuns says which run opened each open change request of a repository;
	// Store.ListOpenChangeRequestRuns when nil.
	OpenRuns func(ctx context.Context, repo string) (map[int]uuid.UUID, error)
	Now      func() time.Time
	Log      *slog.Logger

	// complained remembers the configuration error last logged per project, so
	// an invalid one does not log at every pass.
	complained map[uuid.UUID]string
	// stages is the preview stage last read for each project, which taking a
	// preview down needs when the configuration is unreadable or no longer has
	// the stage.
	stages map[uuid.UUID]projectStage
	// notPreviewed remembers the heads already given the not-previewed status.
	notPreviewed map[string]bool
}

// projectStage is what a project's configuration says of its previews, read at
// the primary repository's base head.
type projectStage struct {
	stage    config.Stage
	settings config.StagePreview
}

// project is a project's repositories as linked, in order.
type project struct {
	id      uuid.UUID
	prefix  string
	primary store.ActiveProjectRepo
	repos   []store.ActiveProjectRepo
}

func (p project) repo(name string) (store.ActiveProjectRepo, bool) {
	for _, r := range p.repos {
		if strings.EqualFold(r.FullName, name) {
			return r, true
		}
	}
	return store.ActiveProjectRepo{}, false
}

// Run reconciles until ctx ends, and early when a change request or its CI
// changed on the provider.
func (r *Reconciler) Run(ctx context.Context) {
	sub := r.Hints.Subscribe(hints.Filter{Kinds: []domain.HintKind{domain.HintChangeRequest, domain.HintCI}})
	defer sub.Close()
	interval := cmp.Or(r.Interval, DefaultInterval)
	for {
		if err := r.Tick(ctx); err != nil {
			r.Log.Warn("preview environments", "error", err)
		}
		if _, err := sub.Wait(ctx, interval, nil); err != nil {
			return
		}
	}
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// tick is the state of one pass: what it already asked the providers.
type tick struct {
	open   map[string][]domain.OpenChangeRequest // by repository; nil entry: listing is not supported
	failed map[string]bool                       // repositories whose listing failed
	green  map[string]bool
}

// Tick looks at every project once.
func (r *Reconciler) Tick(ctx context.Context) error {
	listRepos := r.ListRepos
	if listRepos == nil {
		listRepos = r.Store.ListLinkedProjectRepos
	}
	linked, err := listRepos(ctx)
	if err != nil {
		return err
	}
	active, err := r.Store.ListActivePreviews(ctx)
	if err != nil {
		return err
	}
	byProject := map[uuid.UUID]*project{}
	var order []uuid.UUID
	for _, a := range linked {
		p, ok := byProject[a.ProjectID]
		if !ok {
			p = &project{id: a.ProjectID, prefix: a.ProjectKeyPrefix}
			byProject[a.ProjectID] = p
			order = append(order, a.ProjectID)
		}
		p.repos = append(p.repos, a)
		if a.Primary {
			p.primary = a
		}
	}
	previews := map[uuid.UUID][]domain.Preview{}
	for _, p := range active {
		previews[p.ProjectID] = append(previews[p.ProjectID], p)
	}
	t := &tick{open: map[string][]domain.OpenChangeRequest{}, failed: map[string]bool{}, green: map[string]bool{}}
	var errs []error
	for _, id := range order {
		p := byProject[id]
		if p.primary.FullName == "" {
			continue // a project with no primary has no configuration to read
		}
		if err := r.project(ctx, t, p, previews[id]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.prefix, err))
		}
	}
	return errors.Join(errs...)
}

// project reconciles one project's previews.
func (r *Reconciler) project(ctx context.Context, t *tick, p *project, existing []domain.Preview) error {
	cfg, ok, err := snapshot.ResolvePreviewCheck(ctx, r.Files, p.primary.FullName, p.primary.BaseBranch, r.Drivers)
	enabled := true
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		// The project's configuration must be fixed: what exists keeps its
		// settings, and nothing new is made.
		if msg := err.Error(); r.complained[p.id] != msg {
			if r.complained == nil {
				r.complained = map[uuid.UUID]string{}
			}
			r.complained[p.id] = msg
			r.Log.Warn("preview environments are not changed: the project's configuration is invalid", "project", p.prefix, "error", err)
		}
		enabled = false
	case err != nil:
		return err
	case !ok:
		// The project turned environments off or dropped the preview stage.
		delete(r.complained, p.id)
		return r.removeAll(ctx, p, existing, domain.PreviewRemovedConfig)
	default:
		delete(r.complained, p.id)
		if r.stages == nil {
			r.stages = map[uuid.UUID]projectStage{}
		}
		r.stages[p.id] = projectStage{stage: cfg.Stage, settings: cfg.Stage.PreviewSettings(p.primary.FullName)}
	}
	ps, known := r.stages[p.id]
	if !known {
		return nil // invalid from the start: nothing to deploy with
	}

	var errs []error
	if enabled {
		fresh, err := r.sync(ctx, t, p, ps, existing)
		if err != nil {
			errs = append(errs, err)
		}
		existing = fresh
	}
	existing = r.expire(ctx, p, existing)
	existing = r.admit(ctx, p, ps, existing)
	errs = append(errs, r.work(ctx, p, ps, existing)...)
	return errors.Join(errs...)
}

// removeAll takes down every preview of a project that no longer has any.
func (r *Reconciler) removeAll(ctx context.Context, p *project, existing []domain.Preview, reason domain.PreviewRemoveReason) error {
	var errs []error
	for _, pv := range existing {
		pv, ok := r.remove(ctx, pv, reason)
		if !ok {
			continue
		}
		if pv.Status == domain.PreviewRemoving {
			if err := r.startRemove(ctx, p, r.stages[p.id], pv); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// member is an open change request of one of the preview's repositories.
type member struct {
	repo store.ActiveProjectRepo
	cr   domain.OpenChangeRequest
	run  uuid.UUID
}

// group is the change requests that form one preview: those of one run, or one
// change request no run opened.
type group struct {
	run     uuid.UUID
	members []member
}

func (g group) hasRepo(repo string) bool {
	return slices.ContainsFunc(g.members, func(m member) bool { return strings.EqualFold(m.repo.FullName, repo) })
}

func (g group) member(repo string, number int) (member, bool) {
	for _, m := range g.members {
		if strings.EqualFold(m.repo.FullName, repo) && m.cr.Number == number {
			return m, true
		}
	}
	return member{}, false
}

func anchorKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), number)
}

// sync makes the project's previews' desired heads what its open change
// requests are, creates the ones that are missing and ends the ones whose
// change requests are gone. It returns the project's previews as they are then.
func (r *Reconciler) sync(ctx context.Context, t *tick, p *project, ps projectStage, existing []domain.Preview) ([]domain.Preview, error) {
	groups, listed, err := r.groups(ctx, t, p, ps)
	if err != nil {
		return existing, err
	}
	byAnchor := map[string]domain.Preview{}
	byRun := map[uuid.UUID]domain.Preview{}
	for _, pv := range existing {
		byAnchor[anchorKey(pv.AnchorRepo, pv.AnchorNumber)] = pv
		if pv.RunID != nil {
			byRun[*pv.RunID] = pv
		}
	}
	// A preview taken down for its ttl or by a person is not made again until a
	// change request has a new head.
	suppressed := map[string][]domain.PreviewHead{}
	if removed, err := r.Store.ListPreviews(ctx, p.id, true); err == nil {
		for _, pv := range removed {
			if pv.Status == domain.PreviewRemoved && (pv.RemoveReason == domain.PreviewRemovedTTL || pv.RemoveReason == domain.PreviewRemovedEvicted) {
				if _, seen := suppressed[anchorKey(pv.AnchorRepo, pv.AnchorNumber)]; !seen {
					suppressed[anchorKey(pv.AnchorRepo, pv.AnchorNumber)] = pv.Desired
				}
			}
		}
	}

	var errs []error
	present := map[string]bool{}
	for _, g := range groups {
		anchor, prev := r.anchor(p, g, byAnchor, byRun)
		key := anchorKey(anchor.repo.FullName, anchor.cr.Number)
		present[key] = true
		heads, ready, err := r.desired(ctx, t, p, ps, g, prev)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		if !ready {
			continue // a head's CI has not passed yet: it is previewed once it has
		}
		if prev == nil {
			if old, ok := suppressed[key]; ok && sameChanges(old, heads) {
				continue
			}
		} else if prev.Status == domain.PreviewRemoving {
			continue
		}
		pkey := domain.PreviewKey(p.prefix, domain.PreviewSlug(anchor.repo.FullName), anchor.cr.Number, strings.EqualFold(anchor.repo.FullName, p.primary.FullName))
		entries := r.entries(ps, pkey, anchor.cr.Number)
		if prev != nil && domain.PreviewHeadsEqual(prev.Desired, heads) && slices.Equal(prev.Entries, entries) && (g.run == uuid.Nil || prev.RunID != nil) {
			continue
		}
		in := store.PreviewDesired{ProjectID: p.id, Key: pkey, AnchorRepo: anchor.repo.FullName, AnchorNumber: anchor.cr.Number, Desired: heads, Entries: entries,
			PushedAt: r.now(), TTL: time.Duration(ps.settings.TTL)}
		if g.run != uuid.Nil {
			run := g.run
			in.RunID = &run
		}
		if _, err := r.Store.UpsertPreviewDesired(ctx, in); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		if prev == nil {
			r.Log.Info("preview queued", "project", p.prefix, "preview", pkey, "heads", len(heads))
		}
	}

	// A preview whose change requests are no longer open has ended.
	if !listed {
		return r.fresh(ctx, p, existing), errors.Join(errs...)
	}
	for _, pv := range existing {
		if present[anchorKey(pv.AnchorRepo, pv.AnchorNumber)] || pv.Status == domain.PreviewRemoving {
			continue
		}
		reason, ok := r.ended(ctx, p, ps, pv)
		if !ok {
			continue
		}
		r.remove(ctx, pv, reason)
	}
	return r.fresh(ctx, p, existing), errors.Join(errs...)
}

// fresh reads the project's previews again, or keeps old ones when it cannot.
func (r *Reconciler) fresh(ctx context.Context, p *project, old []domain.Preview) []domain.Preview {
	list, err := r.Store.ListPreviews(ctx, p.id, false)
	if err != nil {
		r.Log.Warn("preview environments: reading previews", "project", p.prefix, "error", err)
		return old
	}
	return list
}

// ended says why a preview whose change requests are not among the open ones is
// over: its anchor change request merged or closed, or the project no longer
// deploys its repository. It is not over (false) while the anchor is open, a
// draft or from a fork, or when the provider cannot say.
func (r *Reconciler) ended(ctx context.Context, p *project, ps projectStage, pv domain.Preview) (domain.PreviewRemoveReason, bool) {
	if repo, ok := p.repo(pv.AnchorRepo); !ok || ps.settings.Role(repo.FullName) == domain.PreviewRoleNever {
		return domain.PreviewRemovedConfig, true
	}
	st, err := r.Source.ChangeRequestStatus(ctx, pv.AnchorRepo, pv.AnchorNumber)
	switch {
	case err != nil:
		r.Log.Warn("preview environments: reading a change request", "preview", pv.Key, "error", err)
		return "", false
	case st == domain.ChangeRequestMerged:
		return domain.PreviewRemovedMerged, true
	case st == domain.ChangeRequestClosed || st == domain.ChangeRequestReverted:
		return domain.PreviewRemovedClosed, true
	}
	return "", false
}

// groups lists the open change requests of the project's repositories and
// groups them into previews. listed is false when a repository's change
// requests could not be read, so that nothing is concluded from their absence.
func (r *Reconciler) groups(ctx context.Context, t *tick, p *project, ps projectStage) (out []group, listed bool, err error) {
	listed = true
	byKey := map[string]*group{}
	var order []*group
	var errs []error
	for _, repo := range p.repos {
		if !domain.CapabilitiesFor(repo.Provider).PreviewChecks {
			continue
		}
		open, ok, err := r.listOpen(ctx, t, repo.FullName)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo.FullName, err))
			listed = false
			continue
		}
		if !ok {
			continue
		}
		never := ps.settings.Role(repo.FullName) == domain.PreviewRoleNever
		var runs map[int]uuid.UUID
		if !never {
			if runs, err = r.openRuns(ctx, repo.FullName); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", repo.FullName, err))
				listed = false
				continue
			}
		}
		for _, cr := range open {
			if cr.Fork || cr.Draft || cr.BaseBranch != repo.BaseBranch || cr.HeadSHA == "" {
				continue
			}
			if never {
				r.markNotPreviewed(ctx, p, repo.FullName, cr)
				continue
			}
			m := member{repo: repo, cr: cr, run: runs[cr.Number]}
			key := anchorKey(repo.FullName, cr.Number)
			if m.run != uuid.Nil {
				key = m.run.String()
			}
			g, ok := byKey[key]
			if !ok {
				g = &group{run: m.run}
				byKey[key] = g
				order = append(order, g)
			}
			g.members = append(g.members, m)
		}
	}
	for _, g := range order {
		out = append(out, *g)
	}
	return out, listed, errors.Join(errs...)
}

func (r *Reconciler) listOpen(ctx context.Context, t *tick, repo string) ([]domain.OpenChangeRequest, bool, error) {
	key := strings.ToLower(repo)
	if t.failed[key] {
		return nil, false, errors.New("the change requests could not be listed")
	}
	if open, ok := t.open[key]; ok {
		return open, open != nil, nil
	}
	open, err := r.Source.ListOpenChangeRequests(ctx, repo)
	switch {
	case errors.Is(err, domain.ErrProviderUnsupported):
		t.open[key] = nil
		return nil, false, nil
	case err != nil:
		t.failed[key] = true
		return nil, false, err
	}
	if open == nil {
		open = []domain.OpenChangeRequest{}
	}
	t.open[key] = open
	return open, true, nil
}

func (r *Reconciler) openRuns(ctx context.Context, repo string) (map[int]uuid.UUID, error) {
	if r.OpenRuns != nil {
		return r.OpenRuns(ctx, repo)
	}
	return r.Store.ListOpenChangeRequestRuns(ctx, repo)
}

// markNotPreviewed gives a change request in a repository the stage does not
// deploy the not-previewed status, once per head (D182).
func (r *Reconciler) markNotPreviewed(ctx context.Context, p *project, repo string, cr domain.OpenChangeRequest) {
	key := fmt.Sprintf("%s#%d@%s", strings.ToLower(repo), cr.Number, cr.HeadSHA)
	if r.Statuses == nil || r.notPreviewed[key] {
		return
	}
	desc := fmt.Sprintf("Not previewed: %s is not deployed by the preview stage of %s", repo, p.primary.FullName)
	if err := r.Statuses.SetCommitStatus(ctx, repo, cr.HeadSHA, domain.PreviewStatusContext, domain.CheckSuccess, desc, ""); err != nil {
		if !errors.Is(err, domain.ErrProviderUnsupported) {
			r.Log.Warn("preview environments: setting the not-previewed status", "repo", repo, "change_request", cr.Number, "error", err)
		}
		return
	}
	if r.notPreviewed == nil {
		r.notPreviewed = map[string]bool{}
	}
	r.notPreviewed[key] = true
}

// anchor picks the change request that names a group's preview: the one its
// existing preview has (matched by run, else by any member), else the primary
// repository's, else the first of the project's repositories in order. prev is
// the project's preview of that change request, if there is one.
func (r *Reconciler) anchor(p *project, g group, byAnchor map[string]domain.Preview, byRun map[uuid.UUID]domain.Preview) (member, *domain.Preview) {
	var prev *domain.Preview
	if pv, ok := byRun[g.run]; ok && g.run != uuid.Nil {
		prev = &pv
	}
	for i := 0; prev == nil && i < len(g.members); i++ {
		if pv, ok := byAnchor[anchorKey(g.members[i].repo.FullName, g.members[i].cr.Number)]; ok {
			prev = &pv
		}
	}
	if prev != nil {
		if m, ok := g.member(prev.AnchorRepo, prev.AnchorNumber); ok {
			return m, prev
		}
	}
	position := func(m member) int {
		return slices.IndexFunc(p.repos, func(a store.ActiveProjectRepo) bool { return a.RepositoryID == m.repo.RepositoryID })
	}
	chosen := slices.MinFunc(g.members, func(a, b member) int {
		primary := func(m member) int {
			if strings.EqualFold(m.repo.FullName, p.primary.FullName) {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(primary(a), primary(b)), cmp.Compare(position(a), position(b)), cmp.Compare(a.cr.Number, b.cr.Number))
	})
	pv, ok := byAnchor[anchorKey(chosen.repo.FullName, chosen.cr.Number)]
	if !ok {
		return chosen, nil
	}
	return chosen, &pv
}

// desired is what the group's preview should run: each change request's head
// once its CI is green, and the base branch head of each repository the stage
// deploys that the change does not touch. A change request whose CI is not
// green keeps the head the preview had; one the preview never had a head for
// makes the preview not ready (false).
//
// A repository the change does not touch stays at the base head the preview
// first took until a change request head changes, so that a busy base branch
// does not redeploy every preview, nor keep it from its ttl.
func (r *Reconciler) desired(ctx context.Context, t *tick, p *project, ps projectStage, g group, prev *domain.Preview) ([]domain.PreviewHead, bool, error) {
	var heads []domain.PreviewHead
	changed := prev == nil
	for _, m := range g.members {
		green, err := r.green(ctx, t, m.repo.FullName, m.cr.HeadSHA)
		if err != nil {
			return nil, false, err
		}
		head := domain.PreviewHead{Repo: m.repo.FullName, Number: m.cr.Number, SHA: m.cr.HeadSHA, Role: ps.settings.Role(m.repo.FullName), Branch: m.cr.Branch}
		if !green {
			old, ok := previousHead(prev, m.repo.FullName, m.cr.Number)
			if !ok {
				return nil, false, nil
			}
			old.Role = head.Role
			head = old
		}
		if old, ok := previousHead(prev, head.Repo, head.Number); !ok || old.SHA != head.SHA {
			changed = true
		}
		heads = append(heads, head)
	}
	for _, d := range ps.settings.Deployed() {
		if g.hasRepo(d.Repo) {
			continue
		}
		repo, linked := p.repo(d.Repo)
		if !linked {
			continue
		}
		if old, ok := previousHead(prev, repo.FullName, 0); ok && !changed && old.Base {
			old.Role = ps.settings.Role(repo.FullName)
			heads = append(heads, old)
			continue
		}
		sha, found, err := r.Source.BranchHead(ctx, repo.FullName, repo.BaseBranch)
		switch {
		case err != nil:
			return nil, false, fmt.Errorf("%s head: %w", repo.BaseBranch, err)
		case !found:
			return nil, false, fmt.Errorf("%s has no branch %s", repo.FullName, repo.BaseBranch)
		}
		heads = append(heads, domain.PreviewHead{Repo: repo.FullName, SHA: sha, Role: ps.settings.Role(repo.FullName), Base: true, Branch: repo.BaseBranch})
	}
	return heads, len(heads) > 0, nil
}

// previousHead is the head the preview wants for a repository and change request
// (number 0: its base head).
func previousHead(prev *domain.Preview, repo string, number int) (domain.PreviewHead, bool) {
	if prev == nil {
		return domain.PreviewHead{}, false
	}
	for _, h := range prev.Desired {
		if strings.EqualFold(h.Repo, repo) && h.Number == number {
			return h, true
		}
	}
	return domain.PreviewHead{}, false
}

// green says whether the commit's CI passed, ignoring Frankie's own statuses
// (frankie/preview among them). A commit with no checks yet is not green.
func (r *Reconciler) green(ctx context.Context, t *tick, repo, sha string) (bool, error) {
	key := strings.ToLower(repo) + "@" + sha
	if g, ok := t.green[key]; ok {
		return g, nil
	}
	st, err := r.Source.CommitStatus(ctx, repo, sha)
	if err != nil {
		return false, fmt.Errorf("checks of %s: %w", sha, err)
	}
	own := func(c domain.Check) bool { return strings.HasPrefix(c.Name, domain.StatusContextPrefix) }
	state := st.State
	if slices.ContainsFunc(st.Checks, own) {
		state = domain.CombineChecks(slices.DeleteFunc(slices.Clone(st.Checks), own))
	}
	t.green[key] = state == domain.CheckSuccess
	return t.green[key], nil
}

// entries are the preview's entry points: the first one at <key>.<domain>, the
// others at <key>-<name>.<domain>, each proxied to its upstream with the
// anchor change request's number.
func (r *Reconciler) entries(ps projectStage, key string, anchor int) []domain.PreviewEntry {
	var out []domain.PreviewEntry
	for i, e := range ps.settings.Entries() {
		out = append(out, domain.PreviewEntry{Name: e.Name, Repo: e.Repo, Host: domain.PreviewHost(key, e.Name, i == 0, r.Domain), Upstream: e.UpstreamFor(anchor)})
	}
	return out
}

// sameChanges reports whether two sets of heads carry the same change requests'
// commits, whatever the base heads are.
func sameChanges(a, b []domain.PreviewHead) bool {
	changes := func(heads []domain.PreviewHead) []domain.PreviewHead {
		var out []domain.PreviewHead
		for _, h := range heads {
			if !h.Base {
				out = append(out, domain.PreviewHead{Repo: h.Repo, Number: h.Number, SHA: h.SHA})
			}
		}
		return out
	}
	return domain.PreviewHeadsEqual(changes(a), changes(b))
}

// expire removes the previews that have been idle for their ttl.
func (r *Reconciler) expire(ctx context.Context, p *project, existing []domain.Preview) []domain.Preview {
	now := r.now()
	out := make([]domain.Preview, 0, len(existing))
	for _, pv := range existing {
		switch pv.Status {
		case domain.PreviewQueued, domain.PreviewReady, domain.PreviewFailed:
			if now.After(pv.ExpiresAt) {
				if updated, ok := r.remove(ctx, pv, domain.PreviewRemovedTTL); ok {
					pv = updated
				}
			}
		}
		if pv.Status != domain.PreviewRemoved {
			out = append(out, pv)
		}
	}
	return out
}

// remove starts taking a preview down for reason: a preview that never reached
// the driver is removed at once, the others are removing until their workflow
// has rolled them back. ok is false when the preview is gone already or moved.
func (r *Reconciler) remove(ctx context.Context, pv domain.Preview, reason domain.PreviewRemoveReason) (domain.Preview, bool) {
	to := domain.PreviewRemoving
	if pv.Status == domain.PreviewQueued && (len(pv.DriverState) == 0 || string(pv.DriverState) == "{}") {
		to = domain.PreviewRemoved
	}
	if !pv.Status.CanMoveTo(to) {
		return pv, false
	}
	updated, err := r.Store.TransitionPreview(ctx, pv.ID, pv.Status, to, store.PreviewUpdate{RemoveReason: reason})
	if err != nil {
		if !errors.Is(err, store.ErrConflict) {
			r.Log.Warn("preview environments: removing a preview", "preview", pv.Key, "error", err)
		}
		return pv, false
	}
	r.Log.Info("preview removed", "preview", pv.Key, "reason", reason, "status", updated.Status)
	return updated, true
}

// admit lets the queued previews take the places the stage has, the one that
// waited longest first. A preview being removed still holds its place.
func (r *Reconciler) admit(ctx context.Context, p *project, ps projectStage, existing []domain.Preview) []domain.Preview {
	occupied := 0
	var queued []int
	for i, pv := range existing {
		switch {
		case pv.Status == domain.PreviewQueued:
			queued = append(queued, i)
		case pv.Status.Occupies():
			occupied++
		}
	}
	since := func(pv domain.Preview) time.Time {
		if pv.QueuedAt != nil {
			return *pv.QueuedAt
		}
		return pv.CreatedAt
	}
	slices.SortFunc(queued, func(a, b int) int {
		return cmp.Or(since(existing[a]).Compare(since(existing[b])), strings.Compare(existing[a].ID.String(), existing[b].ID.String()))
	})
	for _, i := range queued {
		if occupied >= ps.settings.MaxPreviews {
			break
		}
		updated, err := r.Store.TransitionPreview(ctx, existing[i].ID, domain.PreviewQueued, domain.PreviewDeploying, store.PreviewUpdate{})
		if err != nil {
			if !errors.Is(err, store.ErrConflict) {
				r.Log.Warn("preview environments: admitting a preview", "preview", existing[i].Key, "error", err)
			}
			continue
		}
		existing[i] = updated
		occupied++
	}
	return existing
}

// work starts the workflow each preview that needs one: a deployment for one
// being deployed, or whose desired heads are not the deployed ones, and a
// removal for one being removed (after canceling a deployment that still runs).
func (r *Reconciler) work(ctx context.Context, p *project, ps projectStage, existing []domain.Preview) []error {
	var errs []error
	for _, pv := range existing {
		switch pv.Status {
		case domain.PreviewReady, domain.PreviewFailed:
			if !pv.NeedsDeploy() {
				continue
			}
			updated, err := r.Store.TransitionPreview(ctx, pv.ID, pv.Status, domain.PreviewDeploying, store.PreviewUpdate{})
			if err != nil {
				if !errors.Is(err, store.ErrConflict) {
					errs = append(errs, fmt.Errorf("%s: %w", pv.Key, err))
				}
				continue
			}
			pv = updated
			fallthrough
		case domain.PreviewDeploying:
			in := activities.PreviewEnvironmentInput{PreviewID: pv.ID.String(), Op: activities.PreviewOpDeploy, Stage: ps.stage,
				Primary: p.primary.FullName, BaseBranch: p.primary.BaseBranch}
			if err := r.Starter.StartPreviewEnvironment(ctx, activities.PreviewEnvironmentWorkflowID(pv.ID.String()), in); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", pv.Key, err))
			}
		case domain.PreviewRemoving:
			if err := r.startRemove(ctx, p, ps, pv); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

func (r *Reconciler) startRemove(ctx context.Context, p *project, ps projectStage, pv domain.Preview) error {
	id := pv.ID.String()
	if err := r.Starter.CancelPreviewEnvironment(ctx, activities.PreviewEnvironmentWorkflowID(id)); err != nil {
		return fmt.Errorf("%s: %w", pv.Key, err)
	}
	in := activities.PreviewEnvironmentInput{PreviewID: id, Op: activities.PreviewOpRemove, Stage: ps.stage, Primary: p.primary.FullName, BaseBranch: p.primary.BaseBranch}
	if err := r.Starter.StartPreviewEnvironment(ctx, activities.PreviewEnvironmentRemoveWorkflowID(id), in); err != nil {
		return fmt.Errorf("%s: %w", pv.Key, err)
	}
	return nil
}
