package scheduler

import (
	"context"
	"errors"
	"fmt"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// dependencyModes tells the run what its dependencies' modes ask of it (D191,
// D199), snapshotted into its input as it starts (invariant 4): the change set
// across issues the issue is a member of, and the versions the issues it waited
// for the release of came out as. A non-empty reason says the issue cannot start
// as declared and is to fail with it.
func (s *Scheduler) dependencyModes(ctx context.Context, is domain.Issue, in *activities.IssueRunInput) (reason string, err error) {
	group, err := s.Store.JointGroupFor(ctx, is)
	switch {
	case errors.Is(err, store.ErrInvalidJointGroup):
		return fmt.Sprintf("could not start: %s", err), nil
	case err != nil:
		return "", fmt.Errorf("find the change set of %s: %w", is.Key, err)
	case group != nil && len(in.Repos) > 0:
		return fmt.Sprintf("could not start: it is in a change set with %d other sub-issues but names no repository, so it runs across all of its project's; add a `Repo: <owner/name>` line to its text", len(group.Members)-1), nil
	case group != nil:
		joint := &activities.JointInput{StoryID: group.StoryID.String()}
		for _, m := range group.Members {
			joint.Members = append(joint.Members, m.IssueID.String())
			if m.IssueID == is.ID {
				joint.Position = m.Position
				continue
			}
			joint.Partners = append(joint.Partners, activities.JointPartner{Key: m.Key, Repo: m.Repo})
		}
		in.Joint = joint
	}
	released, err := s.Store.ReleasedDependencies(ctx, is.ID)
	if err != nil {
		return "", fmt.Errorf("find what %s waited for the release of: %w", is.Key, err)
	}
	for _, r := range released {
		in.Released = append(in.Released, activities.ReleasedInput{Key: r.Key, Title: r.Title, Repo: r.Repo, Version: r.Version, SHA: r.SHA})
	}
	return "", nil
}
