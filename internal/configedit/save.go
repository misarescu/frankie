package configedit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// Issues is what saving a change needs of the issue store: the issue that
// carries the change through the factory (D169).
type Issues interface {
	CreateIssue(ctx context.Context, in store.NewIssue) (domain.Issue, error)
	RequestIssueStart(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error)
	CancelIssue(ctx context.Context, id uuid.UUID, by, reason string) ([]domain.Issue, error)
	// MarkDraftsReady makes the drafts of an issue written to a tracker ready,
	// as a person approving their spec would.
	MarkDraftsReady(ctx context.Context, ids []uuid.UUID, by string) ([]domain.Issue, error)
}

// IssueWriter writes an issue to the project's tracker and records it
// (D174); *issuewrite.Writer satisfies it.
type IssueWriter interface {
	Write(ctx context.Context, req issuewrite.Request) (issuewrite.Result, error)
}

// Errors a save reports besides an *InvalidError.
var (
	// ErrNoChange: every file already reads as proposed.
	ErrNoChange = errors.New("the change leaves every file as it is")
	// ErrStale: a file the change writes changed on the base branch since the
	// editor read it.
	ErrStale = errors.New("a file changed on the base branch since you opened it")
)

// maxMessage bounds the note a person adds to a change.
const maxMessage = 2000

// SaveRequest is a change to save: the files, what the editor saw of the base
// branch, and a note for the reviewer.
type SaveRequest struct {
	Files []File `json:"files"`
	// BaseSHA is the base branch commit the editor read; a file the change
	// writes that changed since is refused (ErrStale). Empty skips the check.
	BaseSHA string `json:"base_sha"`
	Message string `json:"message"`
}

// Saved is where a saved change went.
type Saved struct {
	IssueKey         string   `json:"issue_key"`
	Branch           string   `json:"branch"`
	CommitSHA        string   `json:"commit_sha"`
	ChangeRequest    int      `json:"change_request"`
	ChangeRequestURL string   `json:"change_request_url"`
	Repository       string   `json:"repository"`
	Changes          []Change `json:"changes"`
}

// Save writes a validated change as one commit on a new branch of the
// project's repository, opens its change request and starts the issue that
// carries it (D169). The control plane writes it with the repository's
// connection, not an agent; the issue's run checks the branch with the
// project's gates, asks a person to approve it as a change to `.factory/**`
// (D44) and hands it to the merge queue. `by` is the signed-in person.
func (e *Editor) Save(ctx context.Context, t Target, by string, req SaveRequest) (Saved, error) {
	if len(req.Message) > maxMessage {
		return Saved{}, &InvalidError{Problems: []Problem{{Message: fmt.Sprintf("the note is longer than %d bytes", maxMessage)}}}
	}
	sha, err := e.Repo.ResolveRef(ctx, t.Repo, t.BaseBranch)
	if err != nil {
		return Saved{}, fmt.Errorf("configedit: resolve %s@%s: %w", t.Repo, t.BaseBranch, err)
	}
	res, err := e.validateAt(ctx, t, sha, req.Files)
	if err != nil {
		return Saved{}, err
	}
	if !res.OK {
		return Saved{}, &InvalidError{Problems: res.Problems}
	}
	if len(res.Changes) == 0 {
		return Saved{}, ErrNoChange
	}
	if req.BaseSHA != "" && req.BaseSHA != sha {
		for _, c := range res.Changes {
			then, _, err := e.Repo.FileAt(ctx, t.Repo, c.Path, req.BaseSHA)
			if err != nil {
				return Saved{}, fmt.Errorf("configedit: read %s: %w", c.Path, err)
			}
			now, _, err := e.Repo.FileAt(ctx, t.Repo, c.Path, sha)
			if err != nil {
				return Saved{}, fmt.Errorf("configedit: read %s: %w", c.Path, err)
			}
			if string(then) != string(now) {
				return Saved{}, fmt.Errorf("%w: %s", ErrStale, c.Path)
			}
		}
	}

	writes := make([]domain.FileChange, 0, len(res.Changes))
	for _, f := range req.Files {
		if slices.ContainsFunc(res.Changes, func(c Change) bool { return c.Path == f.Path }) {
			writes = append(writes, domain.FileChange{Path: f.Path, Content: []byte(f.Content), Delete: f.Delete})
		}
	}
	title := titleOf(res.Changes)
	// A change to a member repository names it with a `Repo:` line, so the
	// issue's run works in that repository: its checks, its approval and its
	// merge queue (D189). A change to the primary names none.
	spec := specOf(t, res.Changes, by, req.Message)
	if t.Member {
		spec = domain.WithRepoLine(spec, t.Repo)
	}
	issue, err := e.createIssue(ctx, t.ProjectID, by, title, spec, acceptance, paths(res.Changes))
	if err != nil {
		return Saved{}, fmt.Errorf("configedit: create issue: %w", err)
	}
	// What failed after the issue exists cancels it, so no ready issue is left
	// that nothing will run.
	abandon := func(why string) {
		if _, cerr := e.Issues.CancelIssue(context.WithoutCancel(ctx), issue.ID, by, why); cerr != nil {
			slog.Warn("configedit: cancel issue", "issue", issue.Key, "error", cerr)
		}
	}
	branch := activities.BranchName(issue.Key, title)
	commit, err := e.Repo.CommitFiles(ctx, t.Repo, branch, sha, writes, issue.Key+": "+title+"\n\n"+commitNote(by, req.Message))
	if err != nil {
		abandon("writing the change failed: " + err.Error())
		return Saved{}, fmt.Errorf("configedit: commit %s: %w", branch, err)
	}
	pr, err := e.Repo.OpenPullRequest(ctx, t.Repo, branch, t.BaseBranch, issue.Key+": "+title, changeRequestBody(issue.Key, res.Changes, by, req.Message))
	if err != nil {
		abandon("opening the change request failed: " + err.Error())
		return Saved{}, fmt.Errorf("configedit: open change request: %w", err)
	}
	saved := Saved{IssueKey: issue.Key, Branch: branch, CommitSHA: commit, ChangeRequest: pr.Number, ChangeRequestURL: pr.URL, Repository: t.Repo, Changes: res.Changes}
	if _, err := e.Issues.RequestIssueStart(ctx, []uuid.UUID{issue.ID}, by); err != nil {
		return Saved{}, fmt.Errorf("configedit: start %s (its change request %s is open): %w", issue.Key, pr.URL, err)
	}
	return saved, nil
}

// createIssue makes the issue that carries a change. In a project whose
// tracker numbers its own issues (Jira, Linear) it is created on the tracker
// first and recorded by its ref, so no number allocated in Postgres can be one
// the tracker hands out later (D231); it then starts as a ready issue, as the
// native one does. Everywhere else it is a native issue.
func (e *Editor) createIssue(ctx context.Context, projectID uuid.UUID, by, title, spec string, criteria, hints []string) (domain.Issue, error) {
	labels := []string{domain.LabelConfigChange, domain.LabelNoFlag}
	if e.Trackers != nil && e.Writer != nil {
		tr, err := e.Trackers.ForProject(ctx, projectID)
		if err != nil {
			return domain.Issue{}, err
		}
		if tr.Capabilities().OwnKeys {
			res, err := e.Writer.Write(ctx, issuewrite.Request{ProjectID: projectID, Type: domain.IssueGeneric, Title: title, Body: spec, Labels: labels,
				AcceptanceCriteria: criteria, FileHints: hints, CreatedBy: by})
			if err != nil {
				return domain.Issue{}, err
			}
			ready, err := e.Issues.MarkDraftsReady(ctx, []uuid.UUID{res.Issue.ID}, by)
			if err != nil || len(ready) == 0 {
				return res.Issue, fmt.Errorf("make %s ready: %w", res.Issue.Key, errors.Join(err, errNoReadyIssue))
			}
			return ready[0], nil
		}
	}
	return e.Issues.CreateIssue(ctx, store.NewIssue{
		ProjectID: projectID, Type: domain.IssueTask, Title: title, Status: domain.IssueReady,
		Spec: spec, AcceptanceCriteria: criteria, Labels: labels, CreatedBy: by, FileHints: hints,
	})
}

var errNoReadyIssue = errors.New("the store returned no issue")

var acceptance = []string{
	"The project's checks pass on the branch.",
	"A person approves the change in the approvals inbox.",
	"The merge queue merges it; issues started after that use the new definitions.",
}

// titleOf names the change after what it touches.
func titleOf(changes []Change) string {
	var wfs, rls []string
	for _, c := range changes {
		if name, ok := nameIn(c.Path, WorkflowsDir); ok {
			wfs = append(wfs, name)
		} else if name, ok := nameIn(c.Path, RolesDir); ok {
			if !slices.Contains(rls, name) { // its prompt may come first
				rls = append(rls, name)
			}
		} else if p := strings.TrimPrefix(c.Path, RolesDir+"/"); strings.HasSuffix(p, ".md") {
			name := strings.TrimSuffix(path.Base(p), ".md")
			if !slices.Contains(rls, name) {
				rls = append(rls, name)
			}
		}
	}
	var parts []string
	if len(wfs) > 0 {
		parts = append(parts, plural("workflow", wfs))
	}
	if len(rls) > 0 {
		parts = append(parts, plural("role", rls))
	}
	return "Change " + strings.Join(parts, " and ")
}

func plural(kind string, names []string) string {
	if len(names) <= 3 {
		if len(names) == 1 {
			return kind + " " + names[0]
		}
		return kind + "s " + strings.Join(names, ", ")
	}
	return fmt.Sprintf("%d %ss", len(names), kind)
}

func paths(changes []Change) []string {
	out := make([]string, len(changes))
	for i, c := range changes {
		out[i] = c.Path
	}
	return out
}

func listChanges(changes []Change) string {
	var b strings.Builder
	for _, c := range changes {
		fmt.Fprintf(&b, "- %s `%s`\n", c.Action, c.Path)
	}
	return b.String()
}

func specOf(t Target, changes []Change, by, message string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s changed the workflows and roles of %s in Frankie's editor. The control plane wrote the files below to this issue's branch; no agent works on it.\n\n%s", by, t.Repo, listChanges(changes))
	if m := strings.TrimSpace(message); m != "" {
		fmt.Fprintf(&b, "\nNote from %s:\n\n%s\n", by, m)
	}
	b.WriteString("\nThe change runs the project's checks, waits for a person to approve it (`.factory/**` is a protected path) and merges through the queue. Runs already started keep the definitions they started with.")
	return b.String()
}

func commitNote(by, message string) string {
	note := "Changed in Frankie's workflow and role editor by " + by + "."
	if m := strings.TrimSpace(message); m != "" {
		note += "\n\n" + m
	}
	return note
}

func changeRequestBody(key string, changes []Change, by, message string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Written by Frankie for %s from the workflow and role editor (%s).\n\n%s", by, key, listChanges(changes))
	if m := strings.TrimSpace(message); m != "" {
		fmt.Fprintf(&b, "\n%s\n", m)
	}
	b.WriteString("\nThe checks run, a person approves it in Frankie's approvals inbox and the merge queue merges it. Issues started after the merge use these definitions.")
	return b.String()
}
