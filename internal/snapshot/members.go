package snapshot

import (
	"context"
	"fmt"

	"github.com/misarescu/frankie/internal/config"
)

// Member is one repository of a project that spans several (M15, D175), as its
// base branch stood when the run started. Only the primary's `.factory/` shapes
// the run; a member contributes its toolchain, which steps read at the commit
// they run on, and what is read here: its base commit, the protected paths its
// own change is judged by (invariant 6) and the hosts its toolchain reaches.
type Member struct {
	Repo    string `json:"repo"`
	BaseSHA string `json:"baseSHA"`
	// ProtectedPaths are the platform's patterns plus the repository's own,
	// read from its base branch like the primary's.
	ProtectedPaths []string `json:"protectedPaths,omitempty"`
	// EgressAllow are the hosts the repository's own egress.allow names;
	// empty for the primary, whose hosts are the snapshot's.
	EgressAllow []string `json:"egressAllow,omitempty"`
}

// MemberRepo names a repository of the project and the branch the run is based
// on in it.
type MemberRepo struct {
	Repo       string
	BaseBranch string
	Primary    bool
}

// WithMembers adds a member for each repository, in the order given, to a
// snapshot resolved for the primary. A member's base commit, protected paths
// and egress hosts are read from its own base branch; a repository that
// cannot be read fails like any read of the primary's does, and one whose
// files are invalid fails as ErrInvalid.
func (s Snapshot) WithMembers(ctx context.Context, r FileReader, repos []MemberRepo) (Snapshot, error) {
	names := make([]string, len(repos))
	for i, m := range repos {
		names[i] = m.Repo
	}
	if err := s.CheckSuiteRepos(names); err != nil {
		return Snapshot{}, err
	}
	s.Members = make([]Member, 0, len(repos))
	for _, m := range repos {
		if m.Primary {
			s.Members = append(s.Members, Member{Repo: m.Repo, BaseSHA: s.BaseSHA, ProtectedPaths: s.ProtectedPaths})
			continue
		}
		rd, err := open(ctx, r, m.Repo, m.BaseBranch)
		if err != nil {
			return Snapshot{}, err
		}
		member := Member{Repo: m.Repo, BaseSHA: rd.sha}
		raw, found, err := rd.read(config.ProtectedPathsFile)
		if err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %s: %w", m.Repo, err)
		}
		var own []string
		if found {
			if own, err = config.ParseProtectedPaths(raw); err != nil {
				return Snapshot{}, fmt.Errorf("snapshot: %w: %s: %w", ErrInvalid, m.Repo, err)
			}
		}
		member.ProtectedPaths = config.ProtectedPatterns(own)
		project, err := rd.project()
		if err != nil {
			return Snapshot{}, fmt.Errorf("%s: %w", m.Repo, err)
		}
		member.EgressAllow = project.Egress.Allow
		s.Members = append(s.Members, member)
	}
	return s, nil
}

// CheckSuiteRepos fails as ErrInvalid when a suite names a repository outside
// repos, the project's (D242). WithMembers calls it for a project of several
// repositories; the caller of a project of one does with that repository.
func (s Snapshot) CheckSuiteRepos(repos []string) error {
	if err := config.CheckSuiteRepos(s.Suites, repos); err != nil {
		return fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
	}
	return nil
}

// MemberFor is the member entry for repo, if the snapshot has one.
func (s Snapshot) MemberFor(repo string) (Member, bool) {
	for _, m := range s.Members {
		if m.Repo == repo {
			return m, true
		}
	}
	return Member{}, false
}
