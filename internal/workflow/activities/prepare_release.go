package activities

import (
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
}

// ReleaseStage is a stage as the release snapshotted it from the project's
// configuration at the released commit (invariant 4, D114).
type ReleaseStage struct {
	Name   string
	Driver string
	Config json.RawMessage
	URL    string `json:",omitempty"`
	Verify string `json:",omitempty"`
	// Rollback: roll a failed deployment back (the stage's rollback setting,
	// or whether its driver can when the stage does not say).
	Rollback bool `json:",omitempty"`
	// ReadyTimeout bounds waiting for the stage to run the release: the
	// stage's readyTimeout, zero when it sets none (D131).
	ReadyTimeout time.Duration `json:",omitempty"`
	// Gate is config.GateHuman when a person approves before the stage
	// deploys (D139).
	Gate string `json:",omitempty"`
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
}

// ReleaseStageFlags is a stage's `flags` as the release snapshotted it. Keys
// are the release's feature flags (ReleasePlan.Flags), set when the release
// has any: the stage then verifies it with them off and then on.
type ReleaseStageFlags struct {
	Driver string
	Config json.RawMessage
	Keys   []string `json:",omitempty"`
}

// ReleasePlan is a prepared release: its ID and the stages it moves through,
// in order. Skip says why nothing is released; Failed why the release was
// recorded as failed before any stage (its stages are invalid).
type ReleasePlan struct {
	ReleaseID string         `json:",omitempty"`
	Stages    []ReleaseStage `json:",omitempty"`
	Skip      string         `json:",omitempty"`
	Failed    string         `json:",omitempty"`
	Issues    []string       `json:",omitempty"` // keys of the issues it contains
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

// PrepareRelease reads the project's stages from `.factory/config.yaml` at the
// commit and, when it has release stages, records the release of the commit
// with the issues it contains (D110) and starts it (D114):
//   - no project, no configuration or no release stages: nothing is released;
//   - stages that do not parse, that their drivers reject (FR-RL-3), or that
//     need what this deployment cannot do yet (verification without a
//     verifier): the release is recorded as failed with the reason;
//   - a release of the commit that already ended is not released again.
//
// Idempotent: the release of a commit is created once and started once.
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
	if !found {
		return ReleasePlan{Skip: "no " + config.ProjectConfigPath + " at " + req.SHA}, nil
	}
	stages, agent, invalid := a.releaseStages(ctx, raw)
	if invalid == "" && len(stages) == 0 {
		return ReleasePlan{Skip: "the project has no release stages"}, nil
	}

	commits, err := a.projectReleaseCommits(ctx, project.ID, req)
	if err != nil {
		return ReleasePlan{}, err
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
	plan.Stages, plan.Status, plan.Agent = stages, domain.ReleaseInProgress, agent
	return plan, nil
}

// projectReleaseCommits are the commits a release of the request records: the
// ones the request names, and the heads of the repositories it does not.
func (a *Activities) projectReleaseCommits(ctx context.Context, projectID uuid.UUID, req PrepareReleaseRequest) ([]domain.ReleaseCommit, error) {
	repos, err := a.Store.ListProjectRepos(ctx, projectID)
	if err != nil {
		return nil, err
	}
	known := append([]domain.ReleaseCommit{{Repo: req.Repo, SHA: req.SHA}}, req.Commits...)
	return a.releaseCommits(ctx, repos, known)
}

// releaseStages parses and checks the configuration's stages and returns the
// release stages and whether the release agent runs, or why they cannot be used.
func (a *Activities) releaseStages(ctx context.Context, raw []byte) (stages []ReleaseStage, agent bool, invalid string) {
	p, err := config.ParseProject(raw, math.MaxInt)
	if err != nil {
		return nil, false, err.Error()
	}
	if len(p.Stages) == 0 {
		return nil, false, ""
	}
	stages, invalid = a.checkReleaseStages(ctx, p)
	return stages, p.Release.Agent && invalid == "", invalid
}

// checkReleaseStages checks the project's stages against their drivers and
// what this deployment can do.
func (a *Activities) checkReleaseStages(ctx context.Context, p config.Project) (stages []ReleaseStage, invalid string) {
	reg := a.driverRegistry()
	if err := config.ValidateProjectStages(ctx, p, reg); err != nil {
		return nil, err.Error()
	}
	var unsupported []string
	for _, s := range config.ReleaseStages(p.Stages, reg) {
		if s.Verify != "" && a.Verifier == nil {
			unsupported = append(unsupported, fmt.Sprintf("stages.%s: verify %s is not available in this deployment yet", s.Name, s.Verify))
		}
		d, err := reg.Get(s.Driver)
		if err != nil {
			return nil, err.Error()
		}
		rollback := d.Capabilities().Rollback
		if s.Rollback != nil {
			rollback = *s.Rollback
		}
		rs := ReleaseStage{Name: s.Name, Driver: s.Driver, Config: s.Config, URL: s.URL, Verify: s.Verify, Rollback: rollback,
			ReadyTimeout: s.ReadyWithin(), Gate: s.Gate, Progressive: d.Capabilities().Progressive, Steps: s.Steps}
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
