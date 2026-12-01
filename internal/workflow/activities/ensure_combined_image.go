package activities

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/images"
)

// CombinedImageMember is one repository an agent step works in, and the
// commit or branch its toolchain files are read at.
type CombinedImageMember struct {
	Repo string
	// Ref is a branch or a SHA, as for EnsureToolchainImage.
	Ref string
}

// CombinedImageRequest asks for the image of an agent step across repositories.
type CombinedImageRequest struct {
	IssueKey string
	// RunID and StepRunID, when both are set, record a build the step waits
	// for on the step's stream (D93), like EnsureStepImage.
	RunID, StepRunID string
	// Members are the project's repositories, the primary first. Each
	// contributes only its toolchain and dependencies (D164); everything else
	// about the step comes from the primary.
	Members []CombinedImageMember
	// EgressAllow are the hosts the project adds for builds (D80). Builds also
	// reach the hosts each member's own `egress.allow` names.
	EgressAllow []string `json:",omitempty"`
}

// EnsureCombinedToolchainImage returns the image the agent steps of an issue
// run in when it changes several repositories (M15, D164): one image holding
// every member's toolchain and dependencies, built once per set of their
// recorded images (D81) and reused while none of them is rebuilt. Each
// member's own image is ensured first, by the same path single-repo steps and
// gates use, so a gate's image is always on record.
//
// Members without a toolchain add nothing. With one member left that has an
// image, there is nothing to combine: its own image is returned unchanged, and
// "" (the platform base image) when none has one or toolchain images are not
// configured. Idempotent, like EnsureToolchainImage.
func (a *Activities) EnsureCombinedToolchainImage(ctx context.Context, req CombinedImageRequest) (string, error) {
	if len(req.Members) == 0 {
		return "", temporal.NewNonRetryableApplicationError("no repositories to build an image for", "input", nil)
	}
	if a.Toolchain == nil {
		return "", nil
	}
	var progress images.Progress
	if req.RunID != "" && req.StepRunID != "" {
		run, err1 := uuid.Parse(req.RunID)
		step, err2 := uuid.Parse(req.StepRunID)
		if err := errors.Join(err1, err2); err != nil {
			return "", temporal.NewNonRetryableApplicationError("bad id", "input", err)
		}
		progress = a.progressFor(ctx, run, step)
	}
	ref, err := a.combinedImage(ctx, req, progress)
	if errors.Is(err, errInvalidProjectConfig) {
		return "", temporal.NewNonRetryableApplicationError(err.Error(), "config", err)
	}
	return ref, err
}

func (a *Activities) combinedImage(ctx context.Context, req CombinedImageRequest, progress images.Progress) (string, error) {
	sources := make([]toolchainSource, 0, len(req.Members))
	hosts := slices.Clone(req.EgressAllow)
	for _, m := range req.Members {
		src, err := a.readToolchainSource(ctx, m.Repo, m.Ref)
		if err != nil {
			return "", err
		}
		sources = append(sources, src)
		hosts = append(hosts, src.Project.Egress.Allow...)
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	proxy, err := a.egressProxyFor(req.Members[0].Repo, req.IssueKey, hosts, buildEgressTTL)
	if err != nil {
		return "", err
	}

	var built []memberImage
	for _, src := range sources {
		m, err := a.ensureMemberImage(ctx, src, proxy, progress)
		if err != nil {
			return "", err
		}
		if m.Ref != "" {
			built = append(built, m)
		}
	}
	switch len(built) {
	case 0:
		return "", nil
	case 1:
		return built[0].Ref, nil
	}

	spec := images.Combined{Base: a.Agent.RunnerImage}
	repos := make([]string, 0, len(built))
	for _, m := range built {
		repos = append(repos, m.Repo)
		member := images.CombinedMember{Repo: m.Repo, Toolchain: m.Toolchain, Dependencies: m.Dependencies}
		if m.Dependencies != nil {
			member.Files, member.Run = maps.Clone(m.DependencyFiles), m.Project.Dependencies.Run
		} else {
			member.Files = map[string][]byte{"mise.toml": m.MiseToml}
			if len(m.MiseLock) > 0 {
				member.Files["mise.lock"] = m.MiseLock
			}
		}
		spec.Members = append(spec.Members, member)
	}
	if err := spec.Validate(); err != nil {
		return "", fmt.Errorf("%w: combined image: %w", errInvalidProjectConfig, err)
	}
	activity.RecordHeartbeat(ctx, "resolving combined image")
	img, err := a.Toolchain.EnsureWith(ctx, images.CombinedRepository(repos), spec, images.EnsureOptions{EgressProxyURL: proxy, Progress: progress})
	if err != nil {
		return "", err
	}
	a.Log.Info("combined image ready", "repos", repos, "image", img.Ref, "built", img.Built)
	return img.Ref, nil
}
