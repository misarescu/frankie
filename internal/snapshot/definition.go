package snapshot

import (
	"context"
	"fmt"
	"path"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/workflows"
)

// Definition is a workflow definition as a run resolves it: parsed, with the
// roles it uses and every agent step's harness and budget made explicit.
type Definition struct {
	Workflow config.Workflow
	Roles    map[string]config.Role
	// Source is where it came from: "built-in" or the repo path.
	Source string
}

// definition reads the workflow called name, the repo's own copy before the
// built-in one, and resolves its roles the same way (D39, D40). Invalid
// content is ErrInvalid; a failed read is not.
func (rd *reader) definition(name string) (Definition, error) {
	var d Definition
	// The repo's file under the requested name wins, then its file under the
	// name the request is an alias of, then the built-in (D269).
	name, defPath := name, path.Join(WorkflowsDir, name+".yaml")
	raw, found, err := rd.read(defPath)
	if canonical := workflows.Canonical(name); err == nil && !found && canonical != name {
		name, defPath = canonical, path.Join(WorkflowsDir, canonical+".yaml")
		raw, found, err = rd.read(defPath)
	}
	switch {
	case err != nil:
		return Definition{}, fmt.Errorf("snapshot: %w", err)
	case found:
		d.Source = defPath
		if d.Workflow, err = config.ParseWorkflow(raw); err != nil {
			return Definition{}, fmt.Errorf("snapshot: %w: %s: %w", ErrInvalid, defPath, err)
		}
		if d.Workflow.Name != name {
			return Definition{}, fmt.Errorf("snapshot: %w: %s is named %q", ErrInvalid, defPath, d.Workflow.Name)
		}
	default:
		d.Source = "built-in"
		if d.Workflow, err = workflows.Get(name); err != nil {
			return Definition{}, fmt.Errorf("snapshot: %w: workflow %q is neither in %s nor built in: %w", ErrInvalid, name, WorkflowsDir, err)
		}
	}
	if d.Roles, err = rolesResult(config.ResolveRoles(d.Workflow, rd.roleLookup())); err != nil {
		return Definition{}, err
	}
	d.Workflow = config.ApplyRoleDefaults(d.Workflow, d.Roles)
	return d, nil
}

// ResolveDefinition resolves the workflow called name as a run started at
// commit sha of repo would (D169): the checks a snapshot makes of a definition
// and its roles, for an editor that validates a change before it is written.
// A definition the repo must fix is ErrInvalid.
func ResolveDefinition(ctx context.Context, r FileReader, repo, sha, name string) (Definition, error) {
	return (&reader{ctx: ctx, r: r, repo: repo, sha: sha}).definition(name)
}
