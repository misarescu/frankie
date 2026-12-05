package config

import (
	"context"
	"errors"
	"fmt"

	"github.com/misarescu/frankie/internal/drivers"
)

// RepoStages are the stages one repository of a project declares in its own
// `.factory/config.yaml` (D185).
type RepoStages struct {
	Repo string
	// Primary: the repository whose configuration is the project's. Only the
	// primary's stages may include the preview stage.
	Primary bool
	Stages  []Stage
}

// OwnedStage is a stage and the repository that declares it, whose commit the
// stage deploys (D185).
type OwnedStage struct {
	Repo  string
	Stage Stage
}

// ProjectStages checks the stages of every repository of a project and returns
// them in the order a release runs them (D185): the repositories in the
// project's order, each one's stages in its own, except that the progressive
// stage, which publishes the release's flags and starts their rollouts, runs
// last of all, as D161 has it come last of its repository's. p is the primary's
// configuration, whose `flags` the whole project follows. Each repository's
// stages are checked as a project's stages are (ValidateProjectStages); across
// the project, a stage name is declared once, the preview stage is the
// primary's, and at most one stage is progressive. repos is in the project's
// order.
func ProjectStages(ctx context.Context, p Project, repos []RepoStages, ds StageDrivers) ([]OwnedStage, error) {
	var errs []error
	owner := map[string]string{}
	progressive := ""
	for _, r := range repos {
		own := p
		own.Stages = r.Stages
		if err := ValidateProjectStages(ctx, own, ds); err != nil {
			if !r.Primary {
				err = fmt.Errorf("%s: %w", r.Repo, err)
			}
			errs = append(errs, err)
		}
		for _, s := range r.Stages {
			at := "stages." + s.Name
			if first, dup := owner[s.Name]; dup {
				errs = append(errs, fmt.Errorf("%s: %s: %s also declares it, and a project's stage names are unique", ProjectConfigPath, at, first))
			}
			owner[s.Name] = r.Repo
			d, err := ds.Get(s.Driver)
			if err != nil {
				continue // ValidateProjectStages reported it
			}
			if err := drivers.ValidateRepo(ctx, d, r.Repo); err != nil {
				errs = append(errs, fmt.Errorf("stage %s: %w", s.Name, err))
			}
			caps := d.Capabilities()
			if caps.Preview && !r.Primary {
				errs = append(errs, fmt.Errorf("%s: %s: %s: a preview stage belongs to the project's primary repository", r.Repo, ProjectConfigPath, at))
			}
			if caps.Preview && r.Primary {
				names := make([]string, len(repos))
				for i, m := range repos {
					names[i] = m.Repo
				}
				if err := ValidatePreviewRepos(s, names); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", ProjectConfigPath, err))
				}
			}
			if caps.Versions && !p.Release.Agent {
				errs = append(errs, fmt.Errorf("%s: %s: driver %s publishes the release agent's version and notes, so the project needs release.agent", r.Repo, at, s.Driver))
			}
			if caps.Progressive {
				if progressive != "" {
					errs = append(errs, fmt.Errorf("%s: %s: a project has at most one progressive stage, and %s declares one", ProjectConfigPath, at, progressive))
				}
				progressive = r.Repo
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	var ordered, last []OwnedStage
	for _, r := range repos {
		for _, s := range r.Stages {
			if d, err := ds.Get(s.Driver); err == nil && d.Capabilities().Progressive {
				last = append(last, OwnedStage{Repo: r.Repo, Stage: s})
				continue
			}
			ordered = append(ordered, OwnedStage{Repo: r.Repo, Stage: s})
		}
	}
	return append(ordered, last...), nil
}

// ReleaseOwnedStages returns the stages a release moves through, in order: all
// but the preview stage.
func ReleaseOwnedStages(stages []OwnedStage, ds StageDrivers) []OwnedStage {
	var out []OwnedStage
	for _, s := range stages {
		if d, err := ds.Get(s.Stage.Driver); err == nil && d.Capabilities().Preview {
			continue
		}
		out = append(out, s)
	}
	return out
}
