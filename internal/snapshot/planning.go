package snapshot

import (
	"context"

	"github.com/misarescu/frankie/internal/config"
)

// PlanName is the name of the definition planning runs, as recorded on its
// Run ("plan@1").
const PlanName = "plan"

// planDefinition is what planning runs (D178): one read-only agent step with
// the planner role. Like refinement it is not a workflow projects can select.
const planDefinition = `
name: ` + PlanName + `
version: 1
steps:
  - id: plan
    agent: {role: planner}
`

// ResolvePlan snapshots what an epic's planning executes, like
// ResolveRefinement does for a refinement: the planning definition, the
// planner role (the repo's `.factory/roles/planner.yaml` when it has one, else
// the built-in) and the project's issue budget, all read at the head of
// baseBranch.
func ResolvePlan(ctx context.Context, r FileReader, repo, baseBranch string) (Snapshot, error) {
	return resolveOwn(ctx, r, repo, baseBranch, planDefinition, config.ResolvePlanRoles)
}
