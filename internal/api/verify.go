package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// The read side of the Verify pages (M20, D252): a project's targets with the
// latest result of each, its feature map, its runs, and one run with its
// report and evidence. The targets come from `.factory/config.yaml` at the
// base branch head, read through the git provider; a read that fails shows as
// an error in the answer, not as a failed request.

// verifyEvidencePath is where a piece of evidence is served (D249).
const verifyEvidencePath = "/api/verify/evidence/"

// maxVerifyRunList caps the runs one request lists.
const maxVerifyRunList = 200

type verifyReleaseJSON struct {
	ID      uuid.UUID `json:"id"`
	Version string    `json:"version,omitempty"`
	SHA     string    `json:"sha"`
}

// verifyRunJSON is a Verify run as the lists show it.
type verifyRunJSON struct {
	ID      uuid.UUID `json:"id"`
	Project string    `json:"project"`
	Target  string    `json:"target"`
	Trigger string    `json:"trigger"`
	Status  string    `json:"status"`
	Summary string    `json:"summary"`
	// Findings counts the report's findings; Evidence the files it saved.
	Findings    int                `json:"findings"`
	Evidence    int                `json:"evidence"`
	CostUSD     float64            `json:"cost_usd"`
	BudgetUSD   float64            `json:"budget_usd"`
	Release     *verifyReleaseJSON `json:"release,omitempty"`
	RequestedBy string             `json:"requested_by,omitempty"`
	CreatedAt   time.Time          `json:"created_at"`
	StartedAt   *time.Time         `json:"started_at,omitempty"`
	FinishedAt  *time.Time         `json:"finished_at,omitempty"`
	// RunID is the agent run that drove the target, once one started.
	RunID *uuid.UUID `json:"run_id,omitempty"`
}

type verifyMapJSON struct {
	Present    bool   `json:"present"`
	ReadmePath string `json:"readme_path,omitempty"`
	Features   int    `json:"features"`
	// BaseSHA is the branch head the map was read at.
	BaseSHA string `json:"base_sha,omitempty"`
}

type verifyTargetJSON struct {
	Name         string         `json:"name"`
	Stage        string         `json:"stage"`
	URL          string         `json:"url,omitempty"`
	Schedule     string         `json:"schedule,omitempty"`
	NextRunAt    *time.Time     `json:"next_run_at,omitempty"`
	AfterRelease bool           `json:"after_release"`
	OnDemand     bool           `json:"on_demand"`
	BudgetUSD    float64        `json:"budget_usd"`
	Latest       *verifyRunJSON `json:"latest,omitempty"`
}

type verifyOverviewJSON struct {
	Configured bool               `json:"configured"`
	Targets    []verifyTargetJSON `json:"targets"`
	Map        verifyMapJSON      `json:"map"`
	// MaintainSchedule is when verify-maintain checks the map, "" when off.
	MaintainSchedule string `json:"maintain_schedule"`
	// Error says why the configuration could not be read; the rest is then
	// what Frankie knows without it.
	Error string `json:"error,omitempty"`
}

// verifySource is the project's configuration at its base branch head.
type verifySource struct {
	Project config.Project
	SHA     string
	Repo    string
	Files   []string
}

// readVerifySource reads the project's primary repository's config and, when
// listFiles is set, its file listing, at the base branch head.
func (s *Server) readVerifySource(ctx context.Context, projectID uuid.UUID, listFiles bool) (verifySource, error) {
	if s.Editor == nil || s.Editor.Repo == nil {
		return verifySource{}, errors.New("the git host is not reachable from here: no git connection router")
	}
	repos, err := s.Store.ListProjectRepos(ctx, projectID)
	if err != nil {
		return verifySource{}, errors.New("could not read the project's repositories")
	}
	i := slices.IndexFunc(repos, func(r store.ProjectRepo) bool { return r.Primary })
	if i < 0 {
		return verifySource{}, errors.New("the project has no repository")
	}
	repo := repos[i]
	sha, err := s.Editor.Repo.ResolveRef(ctx, repo.FullName, repo.BaseBranch)
	if err != nil {
		s.Log.Warn("verify: resolve base branch", "repository", repo.FullName, "error", err)
		return verifySource{}, errors.New("could not read " + repo.FullName + " at " + repo.BaseBranch)
	}
	raw, found, err := s.Editor.Repo.FileAt(ctx, repo.FullName, config.ProjectConfigPath, sha)
	if err != nil {
		s.Log.Warn("verify: read config", "repository", repo.FullName, "error", err)
		return verifySource{}, errors.New("could not read " + config.ProjectConfigPath)
	}
	out := verifySource{SHA: sha, Repo: repo.FullName}
	var invalid error
	if found {
		if out.Project, err = config.ParseProject(raw, math.MaxInt); err != nil {
			invalid = errors.New(config.ProjectConfigPath + " is not valid: " + err.Error())
		}
	}
	if listFiles {
		if out.Files, _, err = s.Editor.Repo.ListFiles(ctx, repo.FullName, sha); err != nil {
			s.Log.Warn("verify: list files", "repository", repo.FullName, "error", err)
			return out, errors.New("could not list the feature map's files")
		}
	}
	return out, invalid
}

// featureMap says what the file listing holds of the feature map: any Markdown
// under .factory/verify, and how many of them describe a feature.
func featureMap(files []string, sha string) verifyMapJSON {
	m := verifyMapJSON{BaseSHA: sha}
	featuresDir := config.VerifyMapDir + "/features/"
	for _, f := range files {
		if !strings.HasPrefix(f, config.VerifyMapDir+"/") || path.Ext(f) != ".md" {
			continue
		}
		m.Present = true
		if f == config.VerifyMapDir+"/README.md" {
			m.ReadmePath = f
		}
		if strings.HasPrefix(f, featuresDir) && !strings.Contains(strings.TrimPrefix(f, featuresDir), "/") {
			m.Features++
		}
	}
	return m
}

// getVerify is a project's Verify overview: GET /api/projects/{project}/verify.
func (s *Server) getVerify(w http.ResponseWriter, r *http.Request) {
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
	out := verifyOverviewJSON{Targets: []verifyTargetJSON{}}
	src, srcErr := s.readVerifySource(ctx, p.ID, true)
	if srcErr != nil {
		out.Error = srcErr.Error()
	}
	cfg := src.Project.Verify
	out.Configured = cfg.Configured()
	out.MaintainSchedule = cfg.MaintainSchedule()
	out.Map = featureMap(src.Files, src.SHA)

	latest, err := s.Store.LatestVerifyRuns(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	views, err := s.verifyRunViews(ctx, p, latest)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	byTarget := make(map[string]*verifyRunJSON, len(latest))
	for i := range views {
		byTarget[views[i].Target] = &views[i]
	}
	now := time.Now().UTC()
	for _, t := range cfg.Targets {
		budget := t.BudgetUSD
		if budget == 0 {
			budget = config.DefaultVerifyBudgetUSD
		}
		tj := verifyTargetJSON{Name: t.Name, Stage: t.StageName(), URL: t.BaseURL(src.Project.Stages), Schedule: t.Schedule,
			AfterRelease: t.AfterRelease, OnDemand: t.OnDemandAllowed(), BudgetUSD: budget, Latest: byTarget[t.Name]}
		if t.Schedule != "" {
			if sched, err := config.ParseSchedule(t.Schedule); err == nil {
				if next := sched.Next(now); !next.IsZero() {
					tj.NextRunAt = &next
				}
			}
		}
		out.Targets = append(out.Targets, tj)
	}
	writeJSON(w, out)
}

// listVerifyRuns lists a project's Verify runs, newest first:
// GET /api/projects/{project}/verify/runs?target=&limit=.
func (s *Server) listVerifyRuns(w http.ResponseWriter, r *http.Request) {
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
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxVerifyRunList {
			http.Error(w, "limit must be a number from 1 to 200", http.StatusBadRequest)
			return
		}
		limit = n
	}
	runs, err := s.Store.ListVerifyRuns(ctx, p.ID, r.URL.Query().Get("target"), limit)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	views, err := s.verifyRunViews(ctx, p, runs)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, views)
}

// verifyRunViews shapes runs of one project for the lists, with their stats
// read in one query and each release read once.
func (s *Server) verifyRunViews(ctx context.Context, p domain.Project, runs []store.VerifyRun) ([]verifyRunJSON, error) {
	ids := make([]uuid.UUID, len(runs))
	for i, r := range runs {
		ids[i] = r.ID
	}
	stats, err := s.Store.VerifyRunStats(ctx, ids)
	if err != nil {
		return nil, err
	}
	releases := map[uuid.UUID]*verifyReleaseJSON{}
	out := make([]verifyRunJSON, len(runs))
	for i, r := range runs {
		st := stats[r.ID]
		v := verifyRunJSON{ID: r.ID, Project: p.KeyPrefix, Target: r.Target, Trigger: string(r.Trigger), Status: string(r.Status), Summary: r.Summary,
			Findings: st.Findings, Evidence: st.Evidence, CostUSD: st.CostUSD, BudgetUSD: r.BudgetUSD, RequestedBy: r.RequestedBy,
			CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt}
		if n := reportFindings(r.Report); n >= 0 {
			v.Findings = n
		}
		if st.RunID != uuid.Nil {
			id := st.RunID
			v.RunID = &id
		}
		if r.ReleaseID != uuid.Nil {
			rel, seen := releases[r.ReleaseID]
			if !seen {
				if got, err := s.Store.GetRelease(ctx, r.ReleaseID); err == nil {
					rel = &verifyReleaseJSON{ID: got.ID, Version: got.Version, SHA: got.SHA}
				} else if !errors.Is(err, store.ErrNotFound) {
					return nil, err
				}
				releases[r.ReleaseID] = rel
			}
			v.Release = rel
		}
		out[i] = v
	}
	return out, nil
}

// reportFindings counts the findings of a stored report, -1 without one.
func reportFindings(report json.RawMessage) int {
	if len(report) == 0 {
		return -1
	}
	var r struct {
		Findings []json.RawMessage `json:"findings"`
	}
	if json.Unmarshal(report, &r) != nil {
		return -1
	}
	return len(r.Findings)
}

type verifyFindingJSON struct {
	Fingerprint string `json:"fingerprint"`
	Title       string `json:"title"`
	// Action is what the run did with the finding: opened an issue or
	// commented on the open one.
	Action string `json:"action"`
	// IssueKey is Frankie's key for the issue once intake synced it; IssueRef
	// the tracker's reference to it, a URL for most trackers.
	IssueKey string `json:"issue_key,omitempty"`
	IssueRef string `json:"issue_ref,omitempty"`
}

type verifyEvidenceJSON struct {
	ID          uuid.UUID `json:"id"`
	Kind        string    `json:"kind"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	Caption     string    `json:"caption"`
	CreatedAt   time.Time `json:"created_at"`
	URL         string    `json:"url"`
}

// proofEvidenceJSON is one piece of evidence a proof cites, as a release or
// issue page shows it (D286): enough to label it and link to
// /api/verify/evidence/{id}.
type proofEvidenceJSON struct {
	ID      uuid.UUID `json:"id"`
	Caption string    `json:"caption"`
	Kind    string    `json:"kind"`
}

// proofJSON is one release issue's proof (D286): how the issue's behavior was
// proved on a stage, by which Verify run, with the evidence that shows it. It
// is null when no run proved the issue.
type proofJSON struct {
	Status      string              `json:"status"`
	Notes       string              `json:"notes,omitempty"`
	Steps       []string            `json:"steps"`
	VerifyRunID uuid.UUID           `json:"verify_run_id"`
	Evidence    []proofEvidenceJSON `json:"evidence"`
	// ReleaseVersion is the version of the release the proof was made in; only
	// an issue page sets it (D286).
	ReleaseVersion string `json:"release_version,omitempty"`
}

// verifyChangeJSON is one issue a Verify run proved, as the run's page shows
// it (D286).
type verifyChangeJSON struct {
	Issue    string              `json:"issue"`
	Status   string              `json:"status"`
	Notes    string              `json:"notes,omitempty"`
	Steps    []string            `json:"steps"`
	Evidence []proofEvidenceJSON `json:"evidence"`
}

// proofCountsJSON is how many of a release's issues a Verify run proved
// verified, for a release row (D286).
type proofCountsJSON struct {
	Verified int `json:"verified"`
	Total    int `json:"total"`
}

// proofCounts counts, per issue, the newest proof's status (D286): a release
// row reads "N of M verified" from it. changes are oldest first.
func proofCounts(changes []store.VerifyRunChange, issueIDs []uuid.UUID) proofCountsJSON {
	newest := make(map[uuid.UUID]domain.ChangeStatus, len(changes))
	for _, c := range changes {
		newest[c.IssueID] = c.Status
	}
	out := proofCountsJSON{Total: len(issueIDs)}
	for _, id := range issueIDs {
		if newest[id] == domain.ChangeVerified {
			out.Verified++
		}
	}
	return out
}

// evidenceIndex maps evidence rows by id for the proofs that cite them.
func evidenceIndex(rows []store.VerifyEvidence) map[uuid.UUID]store.VerifyEvidence {
	out := make(map[uuid.UUID]store.VerifyEvidence, len(rows))
	for _, e := range rows {
		out[e.ID] = e
	}
	return out
}

// citedEvidence shapes the evidence a proof cites, in the order it cites it,
// skipping a row that no longer exists.
func citedEvidence(ids []uuid.UUID, byID map[uuid.UUID]store.VerifyEvidence) []proofEvidenceJSON {
	out := make([]proofEvidenceJSON, 0, len(ids))
	for _, id := range ids {
		if e, ok := byID[id]; ok {
			out = append(out, proofEvidenceJSON{ID: e.ID, Caption: e.Caption, Kind: string(e.Kind)})
		}
	}
	return out
}

// releaseProofs shapes the proofs a release's Verify runs recorded, with the
// newest proof per issue winning (D286), and the evidence they cite.
func (s *Server) releaseProofs(ctx context.Context, changes []store.VerifyRunChange) (map[uuid.UUID]*proofJSON, error) {
	ids := make([]uuid.UUID, 0)
	seen := map[uuid.UUID]bool{}
	for _, c := range changes {
		for _, id := range c.EvidenceIDs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	rows, err := s.Store.ListVerifyEvidenceByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := evidenceIndex(rows)
	// changes are oldest first, so a later proof of an issue replaces an
	// earlier one.
	out := make(map[uuid.UUID]*proofJSON, len(changes))
	for _, c := range changes {
		out[c.IssueID] = &proofJSON{Status: string(c.Status), Notes: c.Notes, Steps: nonNilStrings(c.Steps), VerifyRunID: c.VerifyRunID, Evidence: citedEvidence(c.EvidenceIDs, byID)}
	}
	return out, nil
}

// issueProof shapes an issue's newest proof, with the version of the release
// it was proved in (D286).
func (s *Server) issueProof(ctx context.Context, c store.VerifyRunChange) (*proofJSON, error) {
	rows, err := s.Store.ListVerifyEvidenceByIDs(ctx, c.EvidenceIDs)
	if err != nil {
		return nil, err
	}
	out := &proofJSON{Status: string(c.Status), Notes: c.Notes, Steps: nonNilStrings(c.Steps), VerifyRunID: c.VerifyRunID, Evidence: citedEvidence(c.EvidenceIDs, evidenceIndex(rows))}
	if c.ReleaseID != uuid.Nil {
		rel, err := s.Store.GetRelease(ctx, c.ReleaseID)
		switch {
		case err == nil:
			out.ReleaseVersion = rel.Version
		case errors.Is(err, store.ErrNotFound):
		default:
			return nil, err
		}
	}
	return out, nil
}

// verifyRunDetailJSON is one Verify run with its report, what it did with the
// findings and its evidence.
type verifyRunDetailJSON struct {
	verifyRunJSON
	MapSHA string `json:"map_sha,omitempty"`
	// Report is the verifier's verify-report; null until the run ends with one.
	Report json.RawMessage `json:"report"`
	// Findings and Files replace the counts of the same names in the run's
	// summary: the shallower field wins when encoding.
	Findings []verifyFindingJSON  `json:"findings"`
	Files    []verifyEvidenceJSON `json:"evidence"`
	// Changes are the proofs the run recorded, one per release issue it was
	// given (D286); empty for a run that proved no issue.
	Changes []verifyChangeJSON `json:"changes"`
}

// getVerifyRun is one Verify run: GET /api/verify-runs/{id}.
func (s *Server) getVerifyRun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid Verify run id", http.StatusBadRequest)
		return
	}
	run, err := s.Store.GetVerifyRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such Verify run", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	p, err := s.Store.GetProject(ctx, run.ProjectID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	views, err := s.verifyRunViews(ctx, p, []store.VerifyRun{run})
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	findings, err := s.Store.ListVerifyFindings(ctx, id)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	files, err := s.Store.ListVerifyEvidence(ctx, id)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	changes, err := s.Store.ListVerifyChangesForRun(ctx, id)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := verifyRunDetailJSON{verifyRunJSON: views[0], MapSHA: run.MapSHA, Report: run.Report,
		Findings: make([]verifyFindingJSON, len(findings)), Files: make([]verifyEvidenceJSON, len(files)), Changes: make([]verifyChangeJSON, len(changes))}
	if len(out.Report) == 0 {
		out.Report = json.RawMessage("null")
	}
	for i, f := range findings {
		out.Findings[i] = verifyFindingJSON{Fingerprint: f.Fingerprint, Title: f.Title, Action: string(f.Action), IssueRef: f.IssueRef}
		if f.IssueID != uuid.Nil {
			if is, err := s.Store.GetIssue(ctx, f.IssueID); err == nil {
				out.Findings[i].IssueKey = is.Key
			}
		}
	}
	for i, e := range files {
		out.Files[i] = verifyEvidenceJSON{ID: e.ID, Kind: string(e.Kind), ContentType: e.ContentType, SizeBytes: e.SizeBytes, Caption: e.Caption,
			CreatedAt: e.CreatedAt, URL: verifyEvidencePath + e.ID.String()}
	}
	byID := evidenceIndex(files)
	for i, c := range changes {
		key := ""
		if is, err := s.Store.GetIssue(ctx, c.IssueID); err == nil {
			key = is.Key
		} else if !errors.Is(err, store.ErrNotFound) {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		out.Changes[i] = verifyChangeJSON{Issue: key, Status: string(c.Status), Notes: c.Notes, Steps: nonNilStrings(c.Steps),
			Evidence: citedEvidence(c.EvidenceIDs, byID)}
	}
	writeJSON(w, out)
}

// locateByVerifyRun finds the project of the route's {id} Verify run.
func locateByVerifyRun(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	run, err := s.Store.GetVerifyRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	return located{all: []uuid.UUID{run.ProjectID}}, nil
}

// gateChecks is what a release gate shows of the checks before its stage
// (D139, D252, D281): its release, the release's deployments to the stages
// before it with their verifications, and the Verify target of the nearest
// earlier stage that has one, with the run the release started on that
// target, whatever its status, or else the target's latest finished run.
// OnRelease says whether that run tested the gate's release: it is the
// release's own, or it started after the release was deployed to the stage
// and before another release started deploying there. Target is empty when
// no earlier stage has a Verify target.
type gateChecks struct {
	Release   *verifyReleaseJSON
	Stages    []deploymentJSON
	Target    string
	Run       *verifyRunJSON
	OnRelease bool
}

// checksOfGate finds the checks for the release gate of a stage, nil for a
// gate that is not a release's. The project's config is read once per
// project in cache.
func (s *Server) checksOfGate(ctx context.Context, runID uuid.UUID, stage string, cache map[uuid.UUID]config.Project) (*gateChecks, error) {
	run, err := s.Store.GetRun(ctx, runID)
	if err != nil || run.ReleaseID == uuid.Nil {
		return nil, ignoreNotFound(err)
	}
	rel, err := s.Store.GetRelease(ctx, run.ReleaseID)
	if err != nil {
		return nil, ignoreNotFound(err)
	}
	deps, err := s.Store.ListDeployments(ctx, rel.ID)
	if err != nil {
		return nil, err
	}
	out := &gateChecks{Release: &verifyReleaseJSON{ID: rel.ID, Version: rel.Version, SHA: rel.SHA}, Stages: []deploymentJSON{}}
	for _, d := range deps {
		if d.Stage != stage {
			out.Stages = append(out.Stages, deploymentView(rel, d))
		}
	}
	proj, seen := cache[rel.ProjectID]
	if !seen {
		src, err := s.readVerifySource(ctx, rel.ProjectID, false)
		if err != nil {
			s.Log.Warn("verify: a release gate's configuration", "project", rel.ProjectID, "error", err)
		}
		proj = src.Project
		cache[rel.ProjectID] = proj
	}
	target, verifiedStage, ok := earlierVerifyTarget(proj, stage)
	if !ok {
		return out, nil
	}
	out.Target = target
	p, err := s.Store.GetProject(ctx, rel.ProjectID)
	if err != nil {
		return nil, err
	}
	shown, err := s.Store.LatestReleaseVerifyRun(ctx, rel.ProjectID, target, rel.ID)
	switch {
	case err == nil:
		out.OnRelease = true
	case errors.Is(err, store.ErrNotFound):
		runs, err := s.Store.ListVerifyRuns(ctx, rel.ProjectID, target, 20)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(runs, func(r store.VerifyRun) bool { return r.Status.Terminal() })
		if i < 0 {
			return out, nil
		}
		shown = runs[i]
		if out.OnRelease, err = s.ranOnRelease(ctx, rel, deps, verifiedStage, shown); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	views, err := s.verifyRunViews(ctx, p, []store.VerifyRun{shown})
	if err != nil {
		return nil, err
	}
	out.Run = &views[0]
	return out, nil
}

// ranOnRelease says whether a Verify run that rel did not start tested rel's
// build on stage: whether the commit the stage served for the repository rel
// deploys there, when the run was created, is rel's commit of it (D281).
func (s *Server) ranOnRelease(ctx context.Context, rel domain.Release, deps []domain.Deployment, stage string, vr store.VerifyRun) (bool, error) {
	i := slices.IndexFunc(deps, func(d domain.Deployment) bool { return d.Stage == stage })
	if i < 0 {
		return false, nil
	}
	repo := cmp.Or(deps[i].Repo, rel.Repo)
	want, ok := rel.CommitOf(repo)
	if !ok {
		return false, nil
	}
	history, err := s.Store.StageDeploymentsBefore(ctx, rel.ProjectID, stage, repo, vr.CreatedAt)
	if err != nil {
		return false, err
	}
	got, known := servedCommit(history, vr.CreatedAt)
	return known && got == want, nil
}

// servedCommit is the commit a stage served at a time, from its deployments
// that started before it, newest first: the newest one's, when it had
// succeeded by then. A deployment rolled back by then left the stage on what
// it served before, so the one before it decides. A deployment still going
// then, or failed without a rollback, leaves it unknown (D281).
func servedCommit(history []store.StageDeployment, at time.Time) (sha string, known bool) {
	for _, d := range history {
		if d.FinishedAt == nil || d.FinishedAt.After(at) {
			return "", false
		}
		switch d.Status {
		case domain.ReleaseSucceeded:
			return d.SHA, d.SHA != ""
		case domain.ReleaseRolledBack:
			continue
		default:
			return "", false
		}
	}
	return "", false
}

func ignoreNotFound(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// earlierVerifyTarget is the target of the nearest stage before stage that
// has one, and that stage.
func earlierVerifyTarget(p config.Project, stage string) (target, targetStage string, ok bool) {
	at := slices.IndexFunc(p.Stages, func(s config.Stage) bool { return s.Name == stage })
	for i := at - 1; i >= 0; i-- {
		for _, t := range p.Verify.Targets {
			if t.StageName() == p.Stages[i].Name {
				return t.Name, p.Stages[i].Name, true
			}
		}
	}
	return "", "", false
}
