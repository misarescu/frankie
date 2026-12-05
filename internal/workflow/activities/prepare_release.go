package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/store"
)

// PrepareReleaseRequest asks to prepare a release of a commit of repo, the
// project's primary repository, with the commits of its other repositories
// (D180). Without commits, a project with member repositories records their
// heads as they are now.
type PrepareReleaseRequest struct {
	Repo    string
	SHA     string
	Commits []domain.ReleaseCommit `json:",omitempty"`
	// ProjectID is the project the release is of (D190); empty for a request
	// from before, which is of the project Repo is the primary of.
	ProjectID string `json:",omitempty"`
	// BaseBranch is the branch SHA is on; empty means the repository's own.
	BaseBranch string `json:",omitempty"`
}

// ReleaseStage is a stage as the release snapshotted it from the project's
// configuration at the released commit (invariant 4, D114).
type ReleaseStage struct {
	Name   string
	Driver string
	// Repo is the repository whose `.factory/config.yaml` declares the stage
	// and whose commit it deploys (D185); empty in a plan from before it,
	// which means the release's primary.
	Repo   string `json:",omitempty"`
	Config json.RawMessage
	URL    string `json:",omitempty"`
	// Verify is how the stage is checked: config.VerifyE2ESuite for the suite
	// e2e, as before suites (the form recorded histories hold), or
	// config.VerifyNamedSuite for another, whose name is VerifySuite (D244).
	Verify      string `json:",omitempty"`
	VerifySuite string `json:",omitempty"`
	// Rollback: roll a failed deployment back (the stage's rollback setting,
	// or whether its driver can when the stage does not say).
	Rollback bool `json:",omitempty"`
	// ReadyTimeout bounds waiting for the stage to run the release: the
	// stage's readyTimeout, zero when it sets none (D131).
	ReadyTimeout time.Duration `json:",omitempty"`
	// Gate is config.GateHuman when a person approves before the stage
	// deploys (D139).
	Gate string `json:",omitempty"`
	// VerifyTargets are the project's Verify targets that start once this
	// stage passed (afterRelease: true, D250), snapshotted with the stage.
	VerifyTargets []string `json:",omitempty"`
	// Progressive: the stage's driver rolls feature flags out (D161). The
	// stage then deploys nothing: it publishes the release's flags, off, and a
	// rollout per flag moves them through Steps.
	Progressive bool `json:",omitempty"`
	// Steps are the rollout's steps, snapshotted with the stage; only on a
	// progressive stage.
	Steps []config.RolloutStep `json:",omitempty"`
	// Flags is the progressive driver that publishes the release's flags to
	// the flag file the stage's app reads, for e2e verification in both flag
	// states (D162); nil when the stage has none.
	Flags *ReleaseStageFlags `json:",omitempty"`
	// Versions: the stage's driver publishes the version and notes of the
	// repository that declares the stage (D196); the workflow then waits for
	// that repository's notes before the stage.
	Versions bool `json:",omitempty"`
}

// ReleaseStageFlags is a stage's `flags` as the release snapshotted it. Keys
// are the release's feature flags (ReleasePlan.Flags), set when the release
// has any: the stage then verifies it with them off and then on.
type ReleaseStageFlags struct {
	Driver string
	Config json.RawMessage
	Keys   []string `json:",omitempty"`
}

// ReleaseRepo is one repository of a prepared release (D185, D186): its
// commit, and whether it gets a version of its own.
type ReleaseRepo struct {
	Repo       string
	SHA        string
	BaseBranch string `json:",omitempty"`
	// Versioned: the release agent writes the repository's notes and the
	// release tags its commit with a version. A repository with no change
	// since its last version is not (D186), and none is when the project has
	// no release agent.
	Versioned bool `json:",omitempty"`
}

// ReleasePlan is a prepared release: its ID and the stages it moves through,
// in order. Skip says why nothing is released; Failed why the release was
// recorded as failed before any stage (its stages are invalid).
type ReleasePlan struct {
	ReleaseID string         `json:",omitempty"`
	Stages    []ReleaseStage `json:",omitempty"`
	// Repos are the release's repositories in the project's order (D185,
	// D186). Empty in a plan from before them: the release is then of the
	// primary alone, as its workflow ran before.
	Repos  []ReleaseRepo `json:",omitempty"`
	Skip   string        `json:",omitempty"`
	Failed string        `json:",omitempty"`
	Issues []string      `json:",omitempty"` // keys of the issues it contains
	// Flags are the feature flags its issues ship behind, sorted, each once
	// (D159); a stage's flagd driver gets them as drivers.Subject.Flags.
	Flags  []string             `json:",omitempty"`
	Status domain.ReleaseStatus `json:",omitempty"`
	// Agent runs the release agent (release.agent at the commit, D129).
	Agent bool `json:",omitempty"`
}

// releaseProject is the project a release request is of: the one it names, else
// the one its repository is the primary of.
func (a *Activities) releaseProject(ctx context.Context, req PrepareReleaseRequest) (domain.Project, error) {
	if id, err := uuid.Parse(req.ProjectID); err == nil {
		return a.Store.GetProject(ctx, id)
	}
	return a.Store.ProjectForPrimaryRepo(ctx, req.Repo)
}

// PrepareRelease reads the stages each repository of the project declares in
// its `.factory/config.yaml` at the commit the release records for it (D185)
// and, when they include release stages, records the release of the commits
// with the issues it contains (D110) and starts it (D114):
//   - no project, no configuration of the primary or no release stage in any
//     repository: nothing is released;
//   - stages that do not parse, that their drivers reject (FR-RL-3), that
//     repeat a name, or that need what this deployment cannot do yet
//     (verification without a verifier): the release is recorded as failed
//     with the reason;
//   - a release of the commits that already ended is not released again.
//
// The plan lists the stages in the order they run and the repositories that
// get a version (D186). Idempotent: the release of the commits is created once
// and started once.
func (a *Activities) PrepareRelease(ctx context.Context, req PrepareReleaseRequest) (ReleasePlan, error) {
	if req.Repo == "" || req.SHA == "" {
		return ReleasePlan{}, temporal.NewNonRetryableApplicationError("prepare release: repo and commit are required", "input", nil)
	}
	project, err := a.releaseProject(ctx, req)
	if errors.Is(err, store.ErrNotFound) {
		return ReleasePlan{Skip: req.Repo + " is not a project"}, nil
	}
	if err != nil {
		return ReleasePlan{}, err
	}
	raw, found, err := a.GitHub.FileAt(ctx, req.Repo, config.ProjectConfigPath, req.SHA)
	if err != nil {
		return ReleasePlan{}, err
	}
	repos, err := a.Store.ListProjectRepos(ctx, project.ID)
	if err != nil {
		return ReleasePlan{}, err
	}
	if !found {
		// Nothing is released: no repository declares a stage (D199).
		if err := a.releaseNotNeeded(ctx, project.ID, repos, req.Repo, nil); err != nil {
			return ReleasePlan{}, err
		}
		return ReleasePlan{Skip: "no " + config.ProjectConfigPath + " at " + req.SHA}, nil
	}
	known := append([]domain.ReleaseCommit{{Repo: req.Repo, SHA: req.SHA}}, req.Commits...)
	commits, err := a.releaseCommits(ctx, repos, known)
	if err != nil {
		return ReleasePlan{}, err
	}
	stages, agent, invalid, err := a.releaseStages(ctx, req.Repo, raw, commits)
	if err != nil {
		return ReleasePlan{}, err
	}
	if invalid == "" {
		if err := a.releaseNotNeeded(ctx, project.ID, repos, req.Repo, stages); err != nil {
			return ReleasePlan{}, err
		}
		if len(stages) == 0 {
			return ReleasePlan{Skip: "the project has no release stages"}, nil
		}
	}

	rel, _, err := a.Store.CreateRelease(ctx, store.NewRelease{ProjectID: project.ID, Repo: req.Repo, SHA: req.SHA, Commits: commits})
	if err != nil {
		return ReleasePlan{}, err
	}
	plan := ReleasePlan{ReleaseID: rel.ID.String(), Status: rel.Status}
	if plan.Issues, plan.Flags, err = a.issueKeys(ctx, rel); err != nil {
		return ReleasePlan{}, err
	}
	switch rel.Status {
	case domain.ReleasePending:
	case domain.ReleaseInProgress:
		// A retry after starting it: go on.
	default:
		plan.Skip = fmt.Sprintf("the release of %s already %s", req.SHA, rel.Status)
		return plan, nil
	}
	if invalid != "" {
		if _, err := a.Store.TransitionRelease(ctx, rel.ID, rel.Status, domain.ReleaseFailed, invalid); err != nil {
			return ReleasePlan{}, err
		}
		plan.Failed, plan.Status = invalid, domain.ReleaseFailed
		return plan, nil
	}
	if rel.Status == domain.ReleasePending {
		if _, err := a.Store.TransitionRelease(ctx, rel.ID, domain.ReleasePending, domain.ReleaseInProgress, ""); err != nil {
			return ReleasePlan{}, err
		}
	}
	for i := range stages {
		if stages[i].Flags != nil {
			stages[i].Flags.Keys = plan.Flags
		}
	}
	if plan.Repos, err = a.releaseRepos(ctx, rel, repos, req.BaseBranch, agent); err != nil {
		return ReleasePlan{}, err
	}
	plan.Stages, plan.Status, plan.Agent = stages, domain.ReleaseInProgress, agent
	return plan, nil
}

// releaseNotNeeded records that the project's merged issues whose changes are
// only in repositories that declare none of the release's stages need no
// release (D199): nothing deploys them, so an issue that waits for their
// release (D191) takes their merge as it. primary is the repository the release
// was asked on, which declares the stages whose Repo is empty.
func (a *Activities) releaseNotNeeded(ctx context.Context, projectID uuid.UUID, repos []store.ProjectRepo, primary string, stages []ReleaseStage) error {
	declaring := map[string]bool{}
	for _, s := range stages {
		declaring[cmp.Or(s.Repo, primary)] = true
	}
	var without []string
	for _, r := range repos {
		if !declaring[r.FullName] {
			without = append(without, r.FullName)
		}
	}
	if len(repos) == 0 && !declaring[primary] {
		without = append(without, primary)
	}
	if len(without) == 0 {
		return nil
	}
	_, err := a.Store.MarkReleaseNotNeeded(ctx, projectID, without)
	return err
}

// releaseRepos lists the repositories of a release with their commits and which
// of them get a version (D186): with the release agent on, those that have
// none yet and those whose commit is not the one their last version names.
func (a *Activities) releaseRepos(ctx context.Context, rel domain.Release, repos []store.ProjectRepo, primaryBranch string, agent bool) ([]ReleaseRepo, error) {
	out := make([]ReleaseRepo, 0, len(rel.Commits))
	for _, c := range rel.Commits {
		r := ReleaseRepo{Repo: c.Repo, SHA: c.SHA}
		for _, pr := range repos {
			if pr.FullName == c.Repo {
				r.BaseBranch = pr.BaseBranch
			}
		}
		if c.Repo == rel.Repo {
			r.BaseBranch = cmp.Or(primaryBranch, r.BaseBranch)
		}
		if agent {
			_, sha, ok, err := a.Store.LatestRepoVersion(ctx, rel.ProjectID, c.Repo, rel.ID)
			if err != nil {
				return nil, err
			}
			r.Versioned = !ok || sha != c.SHA
		}
		out = append(out, r)
	}
	return out, nil
}

// releaseStages reads the stages of every repository the release records, the
// primary's from raw and each member's at its commit (D185), checks them
// together against their drivers and what this deployment can do, and returns
// the release stages in the order they run and whether the release agent runs
// (the primary's `release.agent`). invalid says why they cannot be used.
func (a *Activities) releaseStages(ctx context.Context, primary string, raw []byte, commits []domain.ReleaseCommit) (stages []ReleaseStage, agent bool, invalid string, err error) {
	p, perr := config.ParseProject(raw, math.MaxInt)
	if perr != nil {
		return nil, false, perr.Error(), nil
	}
	if len(commits) == 0 {
		commits = []domain.ReleaseCommit{{Repo: primary}}
	}
	var sets []config.RepoStages
	var unreadable []string
	for _, c := range commits {
		if c.Repo == primary {
			sets = append(sets, config.RepoStages{Repo: c.Repo, Primary: true, Stages: p.Stages})
			continue
		}
		mraw, found, err := a.GitHub.FileAt(ctx, c.Repo, config.ProjectConfigPath, c.SHA)
		if err != nil {
			return nil, false, "", err
		}
		if !found {
			continue
		}
		mp, err := config.ParseProject(mraw, math.MaxInt)
		if err != nil {
			unreadable = append(unreadable, c.Repo+": "+err.Error())
			continue
		}
		sets = append(sets, config.RepoStages{Repo: c.Repo, Stages: mp.Stages})
	}
	if len(unreadable) > 0 {
		return nil, false, strings.Join(unreadable, "; "), nil
	}
	reg := a.driverRegistry()
	owned, verr := config.ProjectStages(ctx, p, sets, reg)
	if verr != nil {
		return nil, false, verr.Error(), nil
	}
	stages, invalid = a.checkReleaseStages(reg, config.ReleaseOwnedStages(owned, reg))
	for i := range stages {
		for _, t := range p.Verify.Targets {
			if t.AfterRelease && t.StageName() == stages[i].Name {
				stages[i].VerifyTargets = append(stages[i].VerifyTargets, t.Name)
			}
		}
	}
	return stages, p.Release.Agent && invalid == "", invalid, nil
}

// checkReleaseStages makes the release's stages of the checked ones, and checks
// them against what this deployment can do.
func (a *Activities) checkReleaseStages(reg *drivers.Registry, owned []config.OwnedStage) (stages []ReleaseStage, invalid string) {
	var unsupported []string
	for _, o := range owned {
		s := o.Stage
		if s.Verify.Set() && a.Verifier == nil {
			unsupported = append(unsupported, fmt.Sprintf("stages.%s: verify %s is not available in this deployment yet", s.Name, s.Verify.String()))
		}
		d, err := reg.Get(s.Driver)
		if err != nil {
			return nil, err.Error()
		}
		rollback := d.Capabilities().Rollback
		if s.Rollback != nil {
			rollback = *s.Rollback
		}
		rs := ReleaseStage{Name: s.Name, Driver: s.Driver, Repo: o.Repo, Config: s.Config, URL: s.URL, Rollback: rollback,
			ReadyTimeout: s.ReadyWithin(), Gate: s.Gate, Progressive: d.Capabilities().Progressive, Steps: s.Steps, Versions: d.Capabilities().Versions}
		rs.Verify, rs.VerifySuite = s.Verify.Kind()
		if s.Flags != nil {
			rs.Flags = &ReleaseStageFlags{Driver: s.Flags.Driver, Config: s.Flags.Config}
		}
		stages = append(stages, rs)
	}
	if len(unsupported) > 0 {
		return nil, config.ProjectConfigPath + ": " + strings.Join(unsupported, "; ")
	}
	return stages, ""
}

// issueKeys names the issues a release contains.
func (a *Activities) issueKeys(ctx context.Context, rel domain.Release) (keys, flags []string, err error) {
	keys = make([]string, 0, len(rel.IssueIDs))
	for _, id := range rel.IssueIDs {
		is, err := a.Store.GetIssue(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		keys = append(keys, is.Key)
		if is.FlagName != "" && !slices.Contains(flags, is.FlagName) {
			flags = append(flags, is.FlagName)
		}
	}
	slices.Sort(flags)
	return keys, flags, nil
}
