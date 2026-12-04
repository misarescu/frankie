package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// rawIssue is the part of a GitHub issue object intake reads. The list,
// sub-issue and blocked-by endpoints all return these.
type rawIssue struct {
	ID            int64     `json:"id"`
	Number        int       `json:"number"`
	Title         string    `json:"title"`
	Body          string    `json:"body"`
	HTMLURL       string    `json:"html_url"`
	UpdatedAt     time.Time `json:"updated_at"`
	State         string    `json:"state"`
	RepositoryURL string    `json:"repository_url"`
	PullRequest   *struct{} `json:"pull_request"`
	User          struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Type *struct {
		Name string `json:"name"`
	} `json:"type"`
	SubIssuesSummary *struct {
		Total int `json:"total"`
	} `json:"sub_issues_summary"`
	DependenciesSummary *struct {
		BlockedBy int `json:"blocked_by"` // open blockers only
	} `json:"issue_dependencies_summary"`
}

func (r rawIssue) external() domain.ExternalIssue {
	e := domain.ExternalIssue{Ref: r.HTMLURL, Scope: repoFromURL(r.RepositoryURL), Number: r.Number, Title: r.Title,
		Body: r.Body, Author: r.User.Login, Open: r.State == "open", UpdatedAt: r.UpdatedAt}
	for _, l := range r.Labels {
		e.Labels = append(e.Labels, l.Name)
	}
	if r.Type != nil {
		e.SourceType = r.Type.Name
	}
	if r.SubIssuesSummary != nil {
		e.SubIssues = r.SubIssuesSummary.Total
	}
	if r.DependenciesSummary != nil {
		e.OpenBlockers = r.DependenciesSummary.BlockedBy
	}
	return e
}

// repoFromURL turns "https://api.github.com/repos/owner/name" into "owner/name".
func repoFromURL(u string) string {
	_, after, ok := strings.Cut(u, "/repos/")
	if !ok {
		return ""
	}
	return after
}

// ListLabeledIssues returns the open issues (not pull requests) of repo
// ("owner/name") that carry label.
func (c *Client) ListLabeledIssues(ctx context.Context, repo, label string) ([]domain.ExternalIssue, error) {
	q := url.Values{"state": {"open"}, "labels": {label}, "per_page": {"100"}}
	return c.issues(ctx, "/repos/"+repo+"/issues?"+q.Encode())
}

// SubIssues returns an issue's sub-issues, open and closed (GitHub allows at most
// 100 per parent).
func (c *Client) SubIssues(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error) {
	return c.issues(ctx, fmt.Sprintf("/repos/%s/issues/%d/sub_issues?per_page=100", repo, number))
}

// BlockedBy returns the issues an issue is blocked by, open and closed, possibly
// in other repositories.
func (c *Client) BlockedBy(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error) {
	return c.issues(ctx, fmt.Sprintf("/repos/%s/issues/%d/dependencies/blocked_by?per_page=100", repo, number))
}

func (c *Client) issues(ctx context.Context, path string) ([]domain.ExternalIssue, error) {
	var raw []rawIssue
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]domain.ExternalIssue, 0, len(raw))
	for _, r := range raw {
		if r.PullRequest != nil {
			continue
		}
		out = append(out, r.external())
	}
	return out, nil
}

// IssueNumber reads the issue number from a GitHub issue URL
// ("https://github.com/owner/name/issues/42"), the source ref intake stores.
func IssueNumber(ref string) (int, bool) {
	_, n, ok := parseIssueRef(ref)
	return n, ok
}

// parseIssueRef reads the repo ("owner/name") and number from a GitHub issue URL.
func parseIssueRef(ref string) (repo string, number int, ok bool) {
	u, err := url.Parse(ref)
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "issues" || parts[0] == "" || parts[1] == "" {
		return "", 0, false
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n < 1 {
		return "", 0, false
	}
	return parts[0] + "/" + parts[1], n, true
}

// issuePath is the API path of the issue a source ref names.
func issuePath(ref string) (string, error) {
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return "", fmt.Errorf("github: %q is not a GitHub issue URL", ref)
	}
	return fmt.Sprintf("/repos/%s/issues/%d", repo, n), nil
}

// Get reads the issue a source ref names (IssueSource.Get, docs/spec/02).
func (c *Client) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	path, err := issuePath(ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	var raw rawIssue
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusGone) {
			return domain.ExternalIssue{}, fmt.Errorf("%w: %s: %w", domain.ErrExternalIssueGone, ref, err)
		}
		return domain.ExternalIssue{}, err
	}
	return raw.external(), nil
}

// UpdateStatus mirrors a factory status on the issue (IssueSource.UpdateStatus,
// D71): merged closes it as completed, canceled as not planned. Closing a
// closed issue is harmless. Other statuses leave GitHub as it is.
func (c *Client) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	var reason string
	switch status {
	case domain.IssueMerged, domain.IssueReleased:
		reason = "completed"
	case domain.IssueCanceled:
		reason = "not_planned"
	default:
		return nil
	}
	path, err := issuePath(ref)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPatch, path, map[string]string{"state": "closed", "state_reason": reason}, nil)
}

// CreateIssue opens an issue in repo ("owner/name") with labels, which GitHub
// creates when they do not exist yet (D115). A Type is written as a label named
// like it, which intake reads back (D60, D174): organization issue types exist
// on some owners only, and a label works on every repository. A ParentRef makes
// it a sub-issue of that issue and BlockedBy refs its blockers, all in repo; a
// relation GitHub refuses after the issue exists comes back with the issue in a
// *domain.PartialIssueError.
func (c *Client) CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if err := in.Validate(); err != nil {
		return domain.ExternalIssue{}, fmt.Errorf("github: %w", err)
	}
	// Resolve the relations first, so a ref GitHub does not know creates nothing.
	var parent int
	var blockerIDs []int64
	if in.ParentRef != "" {
		var err error
		if parent, err = sameRepoNumber(repo, in.ParentRef); err != nil {
			return domain.ExternalIssue{}, err
		}
	}
	for _, ref := range in.BlockedBy {
		if _, err := sameRepoNumber(repo, ref); err != nil {
			return domain.ExternalIssue{}, err
		}
		blocker, err := c.getRaw(ctx, ref)
		if err != nil {
			return domain.ExternalIssue{}, fmt.Errorf("github: blocker %s: %w", ref, err)
		}
		blockerIDs = append(blockerIDs, blocker.ID)
	}
	var raw rawIssue
	err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/issues", map[string]any{"title": in.Title, "body": in.Body, "labels": in.WithTypeLabel()}, &raw)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	created := raw.external()
	if parent > 0 {
		path := fmt.Sprintf("/repos/%s/issues/%d/sub_issues", repo, parent)
		if err := c.do(ctx, http.MethodPost, path, map[string]any{"sub_issue_id": raw.ID}, nil); err != nil {
			return created, &domain.PartialIssueError{Issue: created, Err: fmt.Errorf("github: add as sub-issue of %s: %w", in.ParentRef, err)}
		}
	}
	for i, id := range blockerIDs {
		path := fmt.Sprintf("/repos/%s/issues/%d/dependencies/blocked_by", repo, raw.Number)
		if err := c.do(ctx, http.MethodPost, path, map[string]any{"issue_id": id}, nil); err != nil {
			return created, &domain.PartialIssueError{Issue: created, Err: fmt.Errorf("github: blocked by %s: %w", in.BlockedBy[i], err)}
		}
	}
	return created, nil
}

// sameRepoNumber is the number of the issue ref names, which must be in repo:
// intake only follows relations inside the project's repository (D60).
func sameRepoNumber(repo, ref string) (int, error) {
	r, n, ok := parseIssueRef(ref)
	if !ok {
		return 0, fmt.Errorf("github: %q is not a GitHub issue URL", ref)
	}
	if !strings.EqualFold(r, repo) {
		return 0, fmt.Errorf("github: %s is in %s, not %s: a relation must stay in the repository", ref, r, repo)
	}
	return n, nil
}

// getRaw reads the issue a source ref names, with its numeric id.
func (c *Client) getRaw(ctx context.Context, ref string) (rawIssue, error) {
	path, err := issuePath(ref)
	if err != nil {
		return rawIssue{}, err
	}
	var raw rawIssue
	return raw, c.do(ctx, http.MethodGet, path, nil, &raw)
}

// Comment adds a comment to the issue (IssueSource.Comment).
func (c *Client) Comment(ctx context.Context, ref, body string) error {
	path, err := issuePath(ref)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, path+"/comments", map[string]string{"body": body}, nil)
}

// UpdateIssueBody replaces the issue's body if it is still as it was at
// ifUpdatedAt (IssueSource.UpdateIssueBody, D153, D157), and returns the issue as
// GitHub now has it. GitHub has no conditional update on an issue, so the check
// reads the issue first: a change landing between the read and the write is
// overwritten, a window of one round trip. A newer issue is returned inside a
// *domain.IssueChangedError and nothing is written.
func (c *Client) UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	if ifUpdatedAt.IsZero() {
		return domain.ExternalIssue{}, errors.New("github: a body update needs the issue's updated_at")
	}
	cur, err := c.Get(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	if !cur.UpdatedAt.Equal(ifUpdatedAt) {
		return domain.ExternalIssue{}, &domain.IssueChangedError{Newer: cur}
	}
	path, err := issuePath(ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	var raw rawIssue
	if err := c.do(ctx, http.MethodPatch, path, map[string]string{"body": body}, &raw); err != nil {
		return domain.ExternalIssue{}, err
	}
	return raw.external(), nil
}
