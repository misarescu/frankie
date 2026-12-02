package activities

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
)

// reservedDirs are directory names under the agent pod's /workspace that a
// repository cannot take: the dependency warm-up (D47) lives in deps.
var reservedDirs = map[string]bool{"deps": true}

var nonDirChar = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// RepoDirs are the directories, under the agent pod's workspace root, that the
// repositories of a multi-repository issue are cloned into: the repository's
// short name, the last segment of its full name. A name another repository
// has taken (or that is reserved) becomes owner-name, then name-2, name-3 and
// so on, in the order of repos, so the same list always gives the same names.
func RepoDirs(repos []RepoRef) []string {
	dirs := make([]string, len(repos))
	taken := map[string]bool{}
	for i, r := range repos {
		parts := strings.Split(strings.Trim(r.FullName, "/"), "/")
		candidates := []string{parts[len(parts)-1]}
		if len(parts) > 1 {
			candidates = append(candidates, strings.Join(parts[len(parts)-2:], "-"))
		}
		dir := ""
		for _, c := range candidates {
			if c = dirName(c); !taken[c] && !reservedDirs[c] {
				dir = c
				break
			}
		}
		for n := 2; dir == ""; n++ {
			if c := fmt.Sprintf("%s-%d", dirName(candidates[0]), n); !taken[c] && !reservedDirs[c] {
				dir = c
			}
		}
		taken[dir] = true
		dirs[i] = dir
	}
	return dirs
}

// dirName makes a repository name usable as one directory name: plain
// characters only and no leading dot, which would hide it (.github).
func dirName(s string) string {
	s = strings.TrimLeft(nonDirChar.ReplaceAllString(s, "-"), ".-")
	if s == "" {
		return "repo"
	}
	return s
}

// primaryRepo is the index of the primary repository: the one marked so, else
// the issue's own, else the first.
func primaryRepo(in IssueRunInput) int {
	for i, r := range in.Repos {
		if r.Primary {
			return i
		}
	}
	for i, r := range in.Repos {
		if r.FullName == in.Repo {
			return i
		}
	}
	return 0
}

// ForRepo is the issue as one of its repositories sees it: that repository
// and its base branch, and no others, so the Activities that work in one
// repository (a gate pod, the merge queue, a change request) treat it as a
// single-repository issue. The source issue's number belongs to the repository
// the issue lives in (in.Repo, the primary): in another repository a change
// request's "Closes #n" would close that repository's own issue n, so it has none.
func (in IssueRunInput) ForRepo(r RepoRef) IssueRunInput {
	if !strings.EqualFold(r.FullName, in.Repo) {
		in.SourceNumber = 0
	}
	in.Repo, in.BaseBranch, in.Repos = r.FullName, r.BaseBranch, nil
	return in
}

// PrimaryIndex is the index of the primary repository among in.Repos: the one
// marked so, else the issue's own, else the first.
func (in IssueRunInput) PrimaryIndex() int { return primaryRepo(in) }

// repoWorkspaces are the runner workspaces of a multi-repository session, one
// per repository in the order of in.Repos, each with a git proxy token scoped
// to its own repository (D21), and the start point the session's prompt is
// written for: the primary's, continuing when any repository's branch exists.
func (a *Activities) repoWorkspaces(ctx context.Context, in IssueRunInput, run StartRunResult, set sessionSettings) ([]*runnerv1.Workspace, StartPoint, error) {
	dirs := RepoDirs(in.Repos)
	primary := primaryRepo(in)
	var primaryStart StartPoint
	continuing := false
	out := make([]*runnerv1.Workspace, 0, len(in.Repos))
	for i, r := range in.Repos {
		rin := in.ForRepo(r)
		start, err := a.startPoint(ctx, rin, run.Branch)
		if err != nil {
			return nil, StartPoint{}, err
		}
		token, err := a.Signer.Issue(a.sessionGrant(rin, run, set), set.timeout+10*time.Minute)
		if err != nil {
			return nil, StartPoint{}, err
		}
		w := a.workspace(rin, run, set, start, token)
		w.Dir = dirs[i]
		out = append(out, w)
		continuing = continuing || start.Continuing
		if i == primary {
			primaryStart = start
		}
	}
	primaryStart.Continuing = continuing
	return out, primaryStart, nil
}

// withRepos makes req a multi-repository start: the workspaces replace the
// single one, and the agent is told which directory is which repository.
func withRepos(req *runnerv1.StartRequest, in IssueRunInput, workspaces []*runnerv1.Workspace) {
	req.Workspace, req.Workspaces = nil, workspaces
	req.SystemPrompt = strings.TrimRight(req.SystemPrompt, "\n") + "\n\n" + repositoriesNote(in.Repos, RepoDirs(in.Repos), primaryRepo(in))
}

// repositoriesNote tells the agent where each repository is.
func repositoriesNote(repos []RepoRef, dirs []string, primary int) string {
	var b strings.Builder
	b.WriteString("This issue spans several repositories. Each is cloned into its own directory under the current directory, " +
		"on your branch, with its own git history. The current directory is not a git repository itself: run git commands inside a repository's directory. " +
		"Change whichever repositories the issue needs, keep each change in the repository it belongs to, and leave the others untouched; " +
		"the factory commits and pushes each repository you changed.\n\nRepositories:\n")
	for i, r := range repos {
		fmt.Fprintf(&b, "- %s = %s (base %s)", dirs[i], r.FullName, r.BaseBranch)
		if i == primary {
			b.WriteString(", the primary repository")
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// repoOutcome is one repository's entry of the runner's done event.
type repoOutcome struct {
	Dir       string
	Branch    string
	CommitSHA string `json:"commit_sha"`
	Pushed    bool
}

// repoResults lists each repository's outcome in the order of in.Repos, from
// the runner's, which are keyed by directory. A repository the runner did not
// report has only its name.
func repoResults(in IssueRunInput, reported []repoOutcome) []RepoSessionResult {
	if len(reported) == 0 {
		return nil
	}
	byDir := map[string]repoOutcome{}
	for _, o := range reported {
		byDir[o.Dir] = o
	}
	dirs := RepoDirs(in.Repos)
	out := make([]RepoSessionResult, len(in.Repos))
	for i, r := range in.Repos {
		o := byDir[dirs[i]]
		out[i] = RepoSessionResult{Repo: r.FullName, Branch: o.Branch, CommitSHA: o.CommitSHA, Pushed: o.Pushed}
	}
	return out
}
