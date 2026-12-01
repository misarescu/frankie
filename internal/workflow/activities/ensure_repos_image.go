package activities

import (
	"context"
	"fmt"
)

// EnsureReposStepImage is EnsureStepImage for an agent step of an issue across
// several repositories (M15, D175): the image holding every repository's
// toolchain and dependencies (D164), each read where the step starts, that is
// on the issue's agent branch where a repository has one and on its base
// branch where it has not. One repository with an image gives its own image.
// A single-repository issue gets EnsureStepImage's answer.
func (a *Activities) EnsureReposStepImage(ctx context.Context, in IssueRunInput, runID, stepRunID, branch string) (string, error) {
	if len(in.Repos) < 2 {
		return a.EnsureStepImage(ctx, in, runID, stepRunID)
	}
	req := CombinedImageRequest{IssueKey: in.IssueKey, RunID: runID, StepRunID: stepRunID, EgressAllow: in.EgressAllow}
	// The primary comes first: its repository names the build's egress grant.
	order := make([]RepoRef, 0, len(in.Repos))
	primary := primaryRepo(in)
	order = append(order, in.Repos[primary])
	for i, r := range in.Repos {
		if i != primary {
			order = append(order, r)
		}
	}
	for _, r := range order {
		start, err := a.startPoint(ctx, in.ForRepo(r), branch)
		if err != nil {
			return "", fmt.Errorf("%s: %w", r.FullName, err)
		}
		req.Members = append(req.Members, CombinedImageMember{Repo: r.FullName, Ref: start.FilesRef})
	}
	return a.EnsureCombinedToolchainImage(ctx, req)
}
