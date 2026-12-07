package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// NewRelease is the input for CreateRelease. Repo and SHA are the primary
// repository's commit; Commits, when the project has member repositories, are
// the commits of every repository in the project's order, the primary's included.
type NewRelease struct {
	ProjectID uuid.UUID
	Repo      string
	SHA       string
	Commits   []domain.ReleaseCommit
}

// releaseCommits is the commits a new release records: the given ones, which
// must name Repo at SHA once and no repository twice, or the primary's alone.
func (in NewRelease) releaseCommits() ([]domain.ReleaseCommit, error) {
	if len(in.Commits) == 0 {
		return []domain.ReleaseCommit{{Repo: in.Repo, SHA: in.SHA}}, nil
	}
	seen := make(map[string]bool, len(in.Commits))
	primary := false
	for _, c := range in.Commits {
		switch {
		case c.Repo == "" || c.SHA == "":
			return nil, errors.New("store: a release's commit needs a repo and a commit")
		case seen[c.Repo]:
			return nil, fmt.Errorf("store: release commits name %s twice", c.Repo)
		}
		seen[c.Repo] = true
		if c.Repo == in.Repo {
			if c.SHA != in.SHA {
				return nil, fmt.Errorf("store: release commits name %s at %s, not the primary's %s", c.Repo, c.SHA, in.SHA)
			}
			primary = true
		}
	}
	if !primary {
		return nil, fmt.Errorf("store: release commits do not name the primary repository %s", in.Repo)
	}
	return in.Commits, nil
}

// memberKey names the members' commits so that the same commits are one
// release (D180): "repo@sha" of each member, sorted by repo, comma-joined.
func memberKey(primary string, commits []domain.ReleaseCommit) string {
	var keys []string
	for _, c := range commits {
		if c.Repo != primary {
			keys = append(keys, c.Repo+"@"+c.SHA)
		}
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

// CreateRelease records a release of a commit of every repository of a project
// with the issues it contains (D110, D180): the project's merged issues whose
// change requests in each repository merged no later than the one that made that
// repository's commit, or every merged one when no recorded merge made it. A
// merged issue is in every release made until one containing it succeeds.
// Creating the release of the same commits again returns the first one, so
// retried Activities stay idempotent; created reports whether this call made it.
func (s *Store) CreateRelease(ctx context.Context, in NewRelease) (rel domain.Release, created bool, err error) {
	if in.ProjectID == uuid.Nil || in.Repo == "" || in.SHA == "" {
		return domain.Release{}, false, errors.New("store: release needs a project, repo and commit")
	}
	commits, err := in.releaseCommits()
	if err != nil {
		return domain.Release{}, false, err
	}
	key := memberKey(in.Repo, commits)
	var id uuid.UUID
	err = s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.InsertRelease(ctx, db.InsertReleaseParams{ID: domain.NewID(), ProjectID: in.ProjectID, Repo: in.Repo, Sha: in.SHA, MemberKey: key})
		if errors.Is(mapErr("", err), ErrNotFound) {
			cur, err := q.GetReleaseByCommit(ctx, db.GetReleaseByCommitParams{ProjectID: in.ProjectID, Repo: in.Repo, Sha: in.SHA, MemberKey: key})
			if err != nil {
				return mapErr("get release", err)
			}
			id = cur.ID
			return nil
		}
		if err != nil {
			return mapErr("insert release", err)
		}
		id, created = row.ID, true
		for i, c := range commits {
			if err := q.InsertReleaseCommit(ctx, db.InsertReleaseCommitParams{ReleaseID: row.ID, Repo: c.Repo, Sha: c.SHA, Position: int32(i + 1)}); err != nil {
				return mapErr("insert release commit", err)
			}
		}
		return mapErr("link release issues", q.LinkReleaseIssues(ctx, db.LinkReleaseIssuesParams{ReleaseID: row.ID, ProjectID: in.ProjectID}))
	})
	if err != nil {
		return domain.Release{}, false, err
	}
	rel, err = s.GetRelease(ctx, id)
	return rel, created, err
}

// GetRelease returns a release with its issues.
func (s *Store) GetRelease(ctx context.Context, id uuid.UUID) (domain.Release, error) {
	row, err := s.q.GetRelease(ctx, id)
	if err != nil {
		return domain.Release{}, mapErr("get release", err)
	}
	return s.releaseWithIssues(ctx, s.q, row)
}

// ListReleases returns a project's latest releases with their issues, newest first.
func (s *Store) ListReleases(ctx context.Context, projectID uuid.UUID, limit int) ([]domain.Release, error) {
	if limit < 1 {
		return nil, errors.New("store: list releases: limit must be positive")
	}
	rows, err := s.q.ListReleasesForProject(ctx, db.ListReleasesForProjectParams{ProjectID: projectID, MaxRows: int32(limit)})
	if err != nil {
		return nil, mapErr("list releases", err)
	}
	out := make([]domain.Release, 0, len(rows))
	for _, r := range rows {
		rel, err := s.releaseWithIssues(ctx, s.q, r)
		if err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	return out, nil
}

// TransitionRelease moves a release between statuses with the same contract as
// TransitionRun: an invalid transition is rejected, a release found in to is
// returned as it is, and one in another status is a conflict. reason, when not
// empty, says why it failed or was rolled back. A release that
// succeeds has reached its last stage, so its issues still merged move to
// released in the same transaction, each with a state_change event (D110).
func (s *Store) TransitionRelease(ctx context.Context, id uuid.UUID, from, to domain.ReleaseStatus, reason string) (domain.Release, error) {
	if !domain.CanTransitionRelease(from, to) {
		return domain.Release{}, fmt.Errorf("store: release %s: %w: %s -> %s", id, domain.ErrInvalidTransition, from, to)
	}
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.TransitionRelease(ctx, db.TransitionReleaseParams{ID: id, FromStatus: string(from), ToStatus: string(to), Reason: reason}); err != nil {
			return mapErr("transition release", err)
		}
		if err := appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "release", ID: id, From: string(from), To: string(to)}); err != nil {
			return err
		}
		if to != domain.ReleaseSucceeded {
			return nil
		}
		issueIDs, err := q.ListReleaseIssueIDs(ctx, id)
		if err != nil {
			return mapErr("list release issues", err)
		}
		for _, issueID := range issueIDs {
			_, err := q.TransitionIssue(ctx, db.TransitionIssueParams{ID: issueID,
				FromStatus: string(domain.IssueMerged), ToStatus: string(domain.IssueReleased)})
			if errors.Is(mapErr("", err), ErrNotFound) {
				continue // released by an earlier release
			}
			if err != nil {
				return mapErr("release issue", err)
			}
			if err := appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "issue", ID: issueID,
				From: string(domain.IssueMerged), To: string(domain.IssueReleased)}); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		cur, getErr := s.GetRelease(ctx, id)
		if getErr != nil {
			return domain.Release{}, getErr
		}
		if cur.Status == to {
			return cur, nil
		}
		return domain.Release{}, fmt.Errorf("store: release %s: %w: expected %s, found %s", id, ErrConflict, from, cur.Status)
	}
	if err != nil {
		return domain.Release{}, err
	}
	return s.GetRelease(ctx, id)
}

// SetReleaseBugIssue records the bug issue a release's failed verification
// opened (D115). The first one recorded stays: a release reports one bug.
func (s *Store) SetReleaseBugIssue(ctx context.Context, id uuid.UUID, ref string) (domain.Release, error) {
	if strings.TrimSpace(ref) == "" {
		return domain.Release{}, errors.New("store: a bug issue needs a reference")
	}
	row, err := s.q.SetReleaseBugIssue(ctx, db.SetReleaseBugIssueParams{ID: id, BugIssueRef: ref})
	if err != nil {
		return domain.Release{}, mapErr("set release bug issue", err)
	}
	return s.releaseWithIssues(ctx, s.q, row)
}

func (s *Store) releaseWithIssues(ctx context.Context, q *db.Queries, r db.Release) (domain.Release, error) {
	ids, err := q.ListReleaseIssueIDs(ctx, r.ID)
	if err != nil {
		return domain.Release{}, mapErr("list release issues", err)
	}
	commits, err := q.ListReleaseCommits(ctx, r.ID)
	if err != nil {
		return domain.Release{}, mapErr("list release commits", err)
	}
	rcs := make([]domain.ReleaseCommit, 0, max(len(commits), 1))
	for _, c := range commits {
		rcs = append(rcs, domain.ReleaseCommit{Repo: c.Repo, SHA: c.Sha})
	}
	if len(rcs) == 0 { // made before releases recorded their commits (D180)
		rcs = append(rcs, domain.ReleaseCommit{Repo: r.Repo, SHA: r.Sha})
	}
	versions, err := q.ListReleaseVersions(ctx, r.ID)
	if err != nil {
		return domain.Release{}, mapErr("list release versions", err)
	}
	rvs := make([]domain.ReleaseVersion, 0, len(versions))
	for _, v := range versions {
		rvs = append(rvs, releaseVersionFromRow(v))
	}
	return domain.Release{
		ID: r.ID, ProjectID: r.ProjectID, Repo: r.Repo, SHA: r.Sha, Commits: rcs, Versions: rvs, Status: domain.ReleaseStatus(r.Status),
		IssueIDs: nonNil(ids), Reason: r.Reason, BugIssueRef: deref(r.BugIssueRef),
		Bump: domain.Bump(r.Bump), Notes: r.Notes, NotesSource: domain.NotesSource(r.NotesSource),
		Version: r.Version, ProviderReleaseURL: r.ProviderReleaseUrl, PublishError: r.PublishError,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, FinishedAt: r.FinishedAt,
	}, nil
}

func releaseVersionFromRow(v db.ReleaseVersion) domain.ReleaseVersion {
	return domain.ReleaseVersion{Repo: v.Repo, SHA: v.Sha, Bump: domain.Bump(v.Bump), Notes: v.Notes, NotesSource: domain.NotesSource(v.NotesSource),
		Version: v.Version, ProviderReleaseURL: v.ProviderReleaseUrl, PublishError: v.PublishError}
}

// SetReleaseNotes records the bump and notes the release agent, or its
// fallback, prepared for a repository of the release (D129, D186); an empty
// repo is the primary, whose are also kept on the release itself.
func (s *Store) SetReleaseNotes(ctx context.Context, id uuid.UUID, repo string, bump domain.Bump, notes string, source domain.NotesSource) (domain.Release, error) {
	switch {
	case !bump.Valid():
		return domain.Release{}, fmt.Errorf("store: release notes: bump %q is not major, minor or patch", bump)
	case !source.Valid():
		return domain.Release{}, fmt.Errorf("store: release notes: source %q is not agent or fallback", source)
	}
	var row db.Release
	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error
		if row, err = q.GetRelease(ctx, id); err != nil {
			return mapErr("get release", err)
		}
		repo = cmp.Or(repo, row.Repo)
		if _, err := q.UpsertReleaseVersionNotes(ctx, db.UpsertReleaseVersionNotesParams{ReleaseID: id, Repo: repo, Bump: string(bump), Notes: notes, NotesSource: string(source)}); err != nil {
			return mapErr("set release notes", err)
		}
		if repo != row.Repo {
			return nil
		}
		row, err = q.SetReleaseNotes(ctx, db.SetReleaseNotesParams{ID: id, Bump: string(bump), Notes: notes, NotesSource: string(source)})
		return mapErr("set release notes", err)
	})
	if err != nil {
		return domain.Release{}, err
	}
	return s.releaseWithIssues(ctx, s.q, row)
}

// SetReleaseVersion records the version a repository of a succeeded release
// got, its provider release, and why publishing it failed, if it did (D129,
// D186); an empty repo is the primary, whose are also kept on the release
// itself. A release that did not succeed gets no version: ErrNotFound.
func (s *Store) SetReleaseVersion(ctx context.Context, id uuid.UUID, repo string, version domain.Version, providerURL, publishError string) (domain.Release, error) {
	var row db.Release
	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error
		if row, err = q.GetRelease(ctx, id); err != nil {
			return mapErr("get release", err)
		}
		repo = cmp.Or(repo, row.Repo)
		if _, err := q.UpsertReleaseVersion(ctx, db.UpsertReleaseVersionParams{ReleaseID: id, Repo: repo, Version: version.String(), ProviderReleaseUrl: providerURL, PublishError: publishError}); err != nil {
			return mapErr("set release version", err)
		}
		if repo != row.Repo {
			return nil
		}
		row, err = q.SetReleaseVersion(ctx, db.SetReleaseVersionParams{ID: id, Version: version.String(), ProviderReleaseUrl: providerURL, PublishError: publishError})
		return mapErr("set release version", err)
	})
	if err != nil {
		return domain.Release{}, err
	}
	return s.releaseWithIssues(ctx, s.q, row)
}

// LatestRepoVersion is the newest version a release of the project, other than
// the excluded one, gave the repository, with the commit it names (D129, D186);
// ok is false when none has one yet.
func (s *Store) LatestRepoVersion(ctx context.Context, projectID uuid.UUID, repo string, exclude uuid.UUID) (v domain.Version, sha string, ok bool, err error) {
	row, err := s.q.LatestRepoVersion(ctx, db.LatestRepoVersionParams{ProjectID: projectID, Repo: repo, ExcludeReleaseID: exclude})
	if err != nil {
		if err = mapErr("latest repo version", err); errors.Is(err, ErrNotFound) {
			return domain.Version{}, "", false, nil
		}
		return domain.Version{}, "", false, err
	}
	v, err = domain.ParseVersion(row.Version)
	if err != nil {
		return domain.Version{}, "", false, fmt.Errorf("store: latest repo version: %w", err)
	}
	return v, row.Sha, true, nil
}

// NewDeployment is the input for CreateDeployment. Repo is the repository whose
// commit the stage deploys (D185); empty means the release's primary.
type NewDeployment struct {
	ReleaseID uuid.UUID
	Stage     string
	Driver    string
	Repo      string
}

// CreateDeployment records a release's deployment to a stage, pending. Creating
// it again returns the first one; a second deployment to the stage with another
// driver is a conflict, since a stage names one driver.
func (s *Store) CreateDeployment(ctx context.Context, in NewDeployment) (domain.Deployment, error) {
	if in.ReleaseID == uuid.Nil || strings.TrimSpace(in.Stage) == "" || strings.TrimSpace(in.Driver) == "" {
		return domain.Deployment{}, errors.New("store: deployment needs a release, stage and driver")
	}
	var out domain.Deployment
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.InsertDeployment(ctx, db.InsertDeploymentParams{ID: domain.NewID(), ReleaseID: in.ReleaseID, Stage: in.Stage, Driver: in.Driver, Repo: in.Repo})
		if errors.Is(mapErr("", err), ErrNotFound) {
			cur, err := q.GetDeploymentByStage(ctx, db.GetDeploymentByStageParams{ReleaseID: in.ReleaseID, Stage: in.Stage})
			if err != nil {
				return mapErr("get deployment", err)
			}
			if cur.Driver != in.Driver {
				return fmt.Errorf("store: release %s already deploys to %s with driver %s, not %s: %w", in.ReleaseID, in.Stage, cur.Driver, in.Driver, ErrConflict)
			}
			out = deploymentFromRow(cur)
			return nil
		}
		if err != nil {
			return mapErr("insert deployment", err)
		}
		out = deploymentFromRow(row)
		return nil
	})
	return out, err
}

// GetDeployment returns one deployment.
func (s *Store) GetDeployment(ctx context.Context, id uuid.UUID) (domain.Deployment, error) {
	row, err := s.q.GetDeployment(ctx, id)
	if err != nil {
		return domain.Deployment{}, mapErr("get deployment", err)
	}
	return deploymentFromRow(row), nil
}

// ListDeployments returns a release's deployments in the order they were created.
func (s *Store) ListDeployments(ctx context.Context, releaseID uuid.UUID) ([]domain.Deployment, error) {
	rows, err := s.q.ListDeployments(ctx, releaseID)
	if err != nil {
		return nil, mapErr("list deployments", err)
	}
	out := make([]domain.Deployment, 0, len(rows))
	for _, r := range rows {
		out = append(out, deploymentFromRow(r))
	}
	return out, nil
}

// StageDeployment is a deployment to a stage as the stage's history reads it:
// which release, how it ended, when, and the commit of one repository it
// deployed (D281).
type StageDeployment struct {
	ReleaseID  uuid.UUID
	Status     domain.ReleaseStatus
	StartedAt  time.Time
	FinishedAt *time.Time
	// SHA is the repository's commit, empty when the release records none.
	SHA string
}

// StageDeploymentsBefore lists the deployments of the project's releases of
// repo to stage that started before before, newest first, at most 20 (D281).
func (s *Store) StageDeploymentsBefore(ctx context.Context, projectID uuid.UUID, stage, repo string, before time.Time) ([]StageDeployment, error) {
	rows, err := s.q.StageDeploymentsBefore(ctx, db.StageDeploymentsBeforeParams{ProjectID: projectID, Stage: stage, Repo: repo, Before: before})
	if err != nil {
		return nil, mapErr("stage deployments before", err)
	}
	out := make([]StageDeployment, len(rows))
	for i, r := range rows {
		out[i] = StageDeployment{ReleaseID: r.ReleaseID, Status: domain.ReleaseStatus(r.Status), FinishedAt: r.FinishedAt, SHA: r.Sha}
		if r.StartedAt != nil {
			out[i].StartedAt = *r.StartedAt
		}
	}
	return out, nil
}

// TransitionDeployment moves a deployment between statuses with the contract of
// TransitionRelease; reason, when not empty, says why it failed or was rolled
// back. Entering in_progress stamps started_at; an outcome stamps finished_at.
func (s *Store) TransitionDeployment(ctx context.Context, id uuid.UUID, from, to domain.ReleaseStatus, reason string) (domain.Deployment, error) {
	if !domain.CanTransitionRelease(from, to) {
		return domain.Deployment{}, fmt.Errorf("store: deployment %s: %w: %s -> %s", id, domain.ErrInvalidTransition, from, to)
	}
	var out domain.Deployment
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.TransitionDeployment(ctx, db.TransitionDeploymentParams{ID: id, FromStatus: string(from), ToStatus: string(to), Reason: reason})
		if err != nil {
			return mapErr("transition deployment", err)
		}
		out = deploymentFromRow(row)
		return appendStateChange(ctx, q, nil, nil, domain.StateChange{Entity: "deployment", ID: id, From: string(from), To: string(to)})
	})
	if errors.Is(err, ErrNotFound) {
		cur, getErr := s.GetDeployment(ctx, id)
		if getErr != nil {
			return domain.Deployment{}, getErr
		}
		if cur.Status == to {
			return cur, nil
		}
		return domain.Deployment{}, fmt.Errorf("store: deployment %s: %w: expected %s, found %s", id, ErrConflict, from, cur.Status)
	}
	return out, err
}

// SetDeploymentDriverState records what the deployment's driver did, replacing
// what it recorded before (D109). It must be a JSON object.
func (s *Store) SetDeploymentDriverState(ctx context.Context, id uuid.UUID, state json.RawMessage) (domain.Deployment, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(state, &obj); err != nil || obj == nil {
		return domain.Deployment{}, fmt.Errorf("store: deployment %s: driver state must be a JSON object", id)
	}
	row, err := s.q.SetDeploymentDriverState(ctx, db.SetDeploymentDriverStateParams{ID: id, DriverState: state})
	if err != nil {
		return domain.Deployment{}, mapErr("set deployment driver state", err)
	}
	return deploymentFromRow(row), nil
}

// SetDeploymentNotDeployed records the repositories of the release's commits
// the stage's driver did not deploy (D180), replacing an earlier record.
func (s *Store) SetDeploymentNotDeployed(ctx context.Context, id uuid.UUID, repos []string) (domain.Deployment, error) {
	row, err := s.q.SetDeploymentNotDeployed(ctx, db.SetDeploymentNotDeployedParams{ID: id, NotDeployed: nonNil(repos)})
	if err != nil {
		return domain.Deployment{}, mapErr("set deployment not deployed", err)
	}
	return deploymentFromRow(row), nil
}

// SetDeploymentVerification records how the deployment's verification ended,
// replacing an earlier record of it (D130).
func (s *Store) SetDeploymentVerification(ctx context.Context, id uuid.UUID, v domain.Verification) (domain.Deployment, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return domain.Deployment{}, fmt.Errorf("store: deployment %s: verification: %w", id, err)
	}
	row, err := s.q.SetDeploymentVerification(ctx, db.SetDeploymentVerificationParams{ID: id, Verification: raw})
	if err != nil {
		return domain.Deployment{}, mapErr("set deployment verification", err)
	}
	return deploymentFromRow(row), nil
}

// AddDeploymentFlagVerification records how the verification of one flag state
// ended (v.FlagState, D162): it becomes the deployment's verification and takes
// its place among its flag verifications, replacing an earlier record of the
// same state.
func (s *Store) AddDeploymentFlagVerification(ctx context.Context, id uuid.UUID, v domain.Verification) (domain.Deployment, error) {
	if v.FlagState == "" {
		return domain.Deployment{}, fmt.Errorf("store: deployment %s: a flag verification needs its flag state", id)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return domain.Deployment{}, fmt.Errorf("store: deployment %s: verification: %w", id, err)
	}
	row, err := s.q.AddDeploymentFlagVerification(ctx, db.AddDeploymentFlagVerificationParams{ID: id, Verification: raw})
	if err != nil {
		return domain.Deployment{}, mapErr("add deployment flag verification", err)
	}
	return deploymentFromRow(row), nil
}

func deploymentFromRow(r db.Deployment) domain.Deployment {
	d := domain.Deployment{
		ID: r.ID, ReleaseID: r.ReleaseID, Stage: r.Stage, Driver: r.Driver, Repo: r.Repo, DriverState: json.RawMessage(r.DriverState),
		Status: domain.ReleaseStatus(r.Status), Reason: r.Reason, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		NotDeployed: r.NotDeployed, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	// Only SetDeploymentVerification writes it, from a domain.Verification.
	var v domain.Verification
	if len(r.Verification) > 0 && json.Unmarshal(r.Verification, &v) == nil {
		d.Verification = &v
	}
	// Only AddDeploymentFlagVerification writes them, from domain.Verifications.
	if len(r.FlagVerifications) > 0 {
		_ = json.Unmarshal(r.FlagVerifications, &d.FlagVerifications)
	}
	return d
}
