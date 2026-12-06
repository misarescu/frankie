package snapshot

import (
	"context"
	"fmt"

	"github.com/misarescu/frankie/internal/config"
)

// RefinementName is the name of the definition refinement runs, as recorded on
// its Run ("refine@1").
const RefinementName = "refine"

// refinementDefinition is what refinement runs (D65): one read-only agent step
// with the refiner role. It is not a workflow projects can select.
const refinementDefinition = `
name: ` + RefinementName + `
version: 1
steps:
  - id: refine
    agent: {role: refiner}
`

// ResolveRefinement snapshots what an issue's refinement executes, like Resolve
// does for its runs: the refinement definition, the refiner role (the repo's
// `.factory/roles/refiner.yaml` when it has one, else the built-in) and the
// project's issue budget, all read at the head of baseBranch.
func ResolveRefinement(ctx context.Context, r FileReader, repo, baseBranch string) (Snapshot, error) {
	return resolveOwn(ctx, r, repo, baseBranch, refinementDefinition, config.ResolveRefinementRoles)
}

// resolveOwn snapshots a built-in one-step definition (refinement's or
// planning's): the definition, its role resolved by resolveRoles, and the
// project's issue budget and egress hosts, all read at the head of baseBranch.
func resolveOwn(ctx context.Context, r FileReader, repo, baseBranch, definition string,
	resolveRoles func(config.Workflow, config.RoleLookup) (map[string]config.Role, error)) (Snapshot, error) {
	rd, err := open(ctx, r, repo, baseBranch)
	if err != nil {
		return Snapshot{}, err
	}
	project, err := rd.project()
	if err != nil {
		return Snapshot{}, err
	}
	return rd.ownSnapshot(project, definition, resolveRoles)
}

// ownSnapshot is resolveOwn for a repo already opened and its config read.
func (rd *reader) ownSnapshot(project config.Project, definition string,
	resolveRoles func(config.Workflow, config.RoleLookup) (map[string]config.Role, error)) (Snapshot, error) {
	w, err := config.ParseWorkflow([]byte(definition))
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: built-in definition: %w", err) // a platform bug, not the repo's
	}
	s := Snapshot{Workflow: w, Source: "built-in", BaseSHA: rd.sha, IssueBudgetUSD: project.Budgets.IssueUSD,
		EgressAllow: project.Egress.Allow}
	if s.Roles, err = rolesResult(resolveRoles(w, rd.roleLookup())); err != nil {
		return Snapshot{}, err
	}
	s.Workflow = config.ApplyRoleDefaults(s.Workflow, s.Roles)
	return s, nil
}
