package controlplane

import (
	"strings"

	"github.com/misarescu/frankie/internal/previewcheck"
	"github.com/misarescu/frankie/internal/store"
)

// previewRepos is the repositories the preview checks poll, one per repository
// however many projects link it (D190): a check is of a change request in a
// repository, and its status is one on the commit.
//
//   - A repository that is the primary of a project is checked against its own
//     .factory/config.yaml, the project's.
//   - One that is only a member is not deployed by any preview stage (their
//     drivers deploy a primary only, D182), so its change requests get the
//     not-previewed status; it names the primary of the first project, by name,
//     that links the repository, which is also where the stage is read to know
//     whether checks are on at all.
//
// linked is every project's repositories, projects by name (ListLinkedProjectRepos).
func previewRepos(linked []store.ActiveProjectRepo) []previewcheck.Repo {
	primary := map[string]store.ActiveProjectRepo{} // project -> its primary
	primaryOf := map[string]bool{}                  // repository -> it is some project's primary
	for _, a := range linked {
		if a.Primary {
			primary[a.ProjectID.String()] = a
			primaryOf[strings.ToLower(a.FullName)] = true
		}
	}
	out := make([]previewcheck.Repo, 0, len(linked))
	seen := map[string]bool{}
	for _, a := range linked {
		key := strings.ToLower(a.FullName)
		if seen[key] {
			continue
		}
		r := previewcheck.Repo{Name: a.FullName, BaseBranch: a.BaseBranch, Provider: a.Provider}
		if !primaryOf[key] {
			p, ok := primary[a.ProjectID.String()]
			if !ok {
				continue // a project with no primary has no configuration to read
			}
			r.ConfigRepo, r.ConfigBranch = p.FullName, p.BaseBranch
			r.NotDeployed = true
		} else if !a.Primary {
			continue // listed under a member link first: the primary's own entry follows
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}
