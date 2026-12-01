package activities

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/guard"
)

// changedFileStatus maps the provider's file statuses to guard's; copied and
// changed files count as modified.
var changedFileStatus = map[string]guard.FileStatus{
	"added": guard.Added, "removed": guard.Removed, "renamed": guard.Renamed,
}

// DetectProtectedChanges inspects the change the run pushed, as the provider
// diffs it from the run's base commit, for protected paths and deleted or
// skipped tests (invariant 6, docs/spec/05). It runs here, in the control
// plane, never in the agent's pod. It also records the changed files on the
// issue for overlap warnings (D63); that record is best effort and never
// changes the report. An issue across several repositories (M15, D175) has
// each changed repository inspected against its own patterns, in one report
// whose paths name the repository's directory.
func (a *Activities) DetectProtectedChanges(ctx context.Context, in IssueRunInput, req GuardRequest) (guard.Report, error) {
	if len(req.Repos) == 0 {
		files, paths, incomplete, err := a.changedFiles(ctx, in.Repo, req.BaseSHA, req.HeadSHA)
		if err != nil {
			return guard.Report{}, err
		}
		a.recordChangedPaths(ctx, in, paths)
		return guard.Check(files, req.Patterns, incomplete), nil
	}
	dirs := repoDirsByName(in.Repos)
	var report guard.Report
	var all []string
	for _, r := range req.Repos {
		files, paths, incomplete, err := a.changedFiles(ctx, r.Repo, r.BaseSHA, r.HeadSHA)
		if err != nil {
			return guard.Report{}, fmt.Errorf("%s: %w", r.Repo, err)
		}
		dir := dirs[r.Repo]
		for _, p := range paths {
			all = append(all, dir+"/"+p)
		}
		own := guard.Check(files, r.Patterns, incomplete)
		for _, p := range own.Protected {
			p.Path = dir + "/" + p.Path
			report.Protected = append(report.Protected, p)
		}
		for _, t := range own.Tests {
			report.Tests = append(report.Tests, dir+": "+t)
		}
		if own.Incomplete != "" {
			if report.Incomplete != "" {
				report.Incomplete += "; "
			}
			report.Incomplete += dir + ": " + own.Incomplete
		}
	}
	a.recordChangedPaths(ctx, in, all)
	return report, nil
}

// changedFiles is the provider's diff of repo from base to head as guard's
// files, with the paths it touches and why the diff is incomplete, if it is.
func (a *Activities) changedFiles(ctx context.Context, repo, base, head string) ([]guard.File, []string, string, error) {
	changed, complete, err := a.GitHub.Compare(ctx, repo, base, head)
	if err != nil {
		return nil, nil, "", err
	}
	files := make([]guard.File, 0, len(changed))
	paths := make([]string, 0, len(changed))
	for _, c := range changed {
		paths = append(paths, c.Filename)
		if c.PreviousFilename != "" {
			paths = append(paths, c.PreviousFilename)
		}
		status, ok := changedFileStatus[c.Status]
		if !ok {
			status = guard.Modified
		}
		files = append(files, guard.File{Path: c.Filename, PreviousPath: c.PreviousFilename, Status: status,
			Patch: c.Patch, PatchMissing: c.Patch == "" && status != guard.Renamed})
	}
	incomplete := ""
	if !complete {
		incomplete = "The change has more files than the provider lists, so it could not be inspected in full"
	}
	return files, paths, incomplete, nil
}

func (a *Activities) recordChangedPaths(ctx context.Context, in IssueRunInput, paths []string) {
	id, err := uuid.Parse(in.IssueID)
	if err != nil {
		return
	}
	if err := a.Store.SetIssueChangedPaths(ctx, id, paths); err != nil {
		a.Log.Warn("record changed paths", "issue", in.IssueKey, "error", err)
	}
}

// repoDirsByName maps each repository's full name to its directory.
func repoDirsByName(repos []RepoRef) map[string]string {
	out := make(map[string]string, len(repos))
	for i, d := range RepoDirs(repos) {
		out[repos[i].FullName] = d
	}
	return out
}
