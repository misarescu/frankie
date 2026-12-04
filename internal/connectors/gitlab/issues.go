package gitlab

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

type rawIssue struct {
	IID         int       `json:"iid"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	WebURL      string    `json:"web_url"`
	UpdatedAt   time.Time `json:"updated_at"`
	State       string    `json:"state"`
	Labels      []string  `json:"labels"`
	IssueType   string    `json:"issue_type"`
	Author      struct {
		Username string `json:"username"`
	} `json:"author"`
	LinkType string `json:"link_type"`
}

func (r rawIssue) external(fallbackRepo string) domain.ExternalIssue {
	repo, _, ok := parseIssueRef(r.WebURL)
	if !ok {
		repo = fallbackRepo
	}
	return domain.ExternalIssue{
		Ref:        r.WebURL,
		Scope:      repo,
		Number:     r.IID,
		Title:      r.Title,
		Body:       r.Description,
		Author:     r.Author.Username,
		Labels:     r.Labels,
		SourceType: r.IssueType,
		Open:       r.State == "opened",
		UpdatedAt:  r.UpdatedAt,
	}
}

// parseIssueRef reads .../<repo>/-/issues/<N> and .../<repo>/-/work_items/<N>:
// gitlab.com returns the latter as the web_url of new issues.
func parseIssueRef(ref string) (repo string, number int, ok bool) {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 2; i+2 < len(parts); i++ {
		if parts[i] == "-" && (parts[i+1] == "issues" || parts[i+1] == "work_items") && i+2 == len(parts)-1 {
			n, err := strconv.Atoi(parts[i+2])
			if err != nil || n < 1 {
				return "", 0, false
			}
			return strings.Join(parts[:i], "/"), n, true
		}
	}
	return "", 0, false
}

// ListLabeledIssues returns open issues in repo carrying label.
func (c *Client) ListLabeledIssues(ctx context.Context, repo, label string) ([]domain.ExternalIssue, error) {
	q := url.Values{"state": {"opened"}, "labels": {label}, "per_page": {"100"}}
	var raw []rawIssue
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/issues?"+q.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]domain.ExternalIssue, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.external(repo))
	}
	return out, nil
}

// SubIssues returns nil because GitLab epics live on groups rather than
// repository-scoped sub-issues.
func (c *Client) SubIssues(_ context.Context, _ string, _ int) ([]domain.ExternalIssue, error) {
	return nil, nil
}

// BlockedBy returns issues linked with link_type == "is_blocked_by".
func (c *Client) BlockedBy(ctx context.Context, repo string, number int) ([]domain.ExternalIssue, error) {
	var raw []rawIssue
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d/links", projectPath(repo), number), nil, &raw); err != nil {
		return nil, err
	}
	var out []domain.ExternalIssue
	for _, r := range raw {
		if r.LinkType == "is_blocked_by" {
			out = append(out, r.external(repo))
		}
	}
	return out, nil
}

// Get fetches one GitLab issue by its web URL.
func (c *Client) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return domain.ExternalIssue{}, fmt.Errorf("gitlab: %q is not a GitLab issue URL", ref)
	}
	var raw rawIssue
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d", projectPath(repo), n), nil, &raw); err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusGone) {
			return domain.ExternalIssue{}, fmt.Errorf("%w: %s: %w", domain.ErrExternalIssueGone, ref, err)
		}
		return domain.ExternalIssue{}, err
	}
	return raw.external(repo), nil
}

// UpdateStatus mirrors merged/released/canceled by closing the GitLab issue.
func (c *Client) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	switch status {
	case domain.IssueMerged, domain.IssueReleased, domain.IssueCanceled:
	default:
		return nil
	}
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return fmt.Errorf("gitlab: %q is not a GitLab issue URL", ref)
	}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("%s/issues/%d", projectPath(repo), n), map[string]string{"state_event": "close"}, nil)
}

// CreateIssue opens an issue in repo. A Type is written as a label named like it,
// which intake reads back (D60). A parent or blockers are refused before anything
// is written (D174): GitLab project issues have no sub-issues, and intake reads no
// GitLab blockers (SubIssues is nil and issues carry no blocker count), so the
// next sync would drop what was written.
func (c *Client) CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if err := in.Validate(); err != nil {
		return domain.ExternalIssue{}, fmt.Errorf("gitlab: %w", err)
	}
	if in.HasRelations() {
		return domain.ExternalIssue{}, fmt.Errorf("gitlab: %w: GitLab issues have no parent, and Frankie reads no blockers from them", domain.ErrIssueRelationUnsupported)
	}
	body := map[string]any{
		"title":       in.Title,
		"description": in.Body,
		"labels":      strings.Join(in.WithTypeLabel(), ","),
	}
	var raw rawIssue
	if err := c.do(ctx, http.MethodPost, projectPath(repo)+"/issues", body, &raw); err != nil {
		return domain.ExternalIssue{}, err
	}
	return raw.external(repo), nil
}

// UpdateIssueBody replaces the issue's description if it is still as it was at
// ifUpdatedAt (D153, D157), and returns the issue as GitLab now has it. GitLab's
// issue update takes no precondition, so the check reads the issue first: a
// change landing between the read and the write is overwritten. A newer issue
// is returned inside a *domain.IssueChangedError and nothing is written.
func (c *Client) UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	if ifUpdatedAt.IsZero() {
		return domain.ExternalIssue{}, errors.New("gitlab: a body update needs the issue's updated_at")
	}
	cur, err := c.Get(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	if !cur.UpdatedAt.Equal(ifUpdatedAt) {
		return domain.ExternalIssue{}, &domain.IssueChangedError{Newer: cur}
	}
	repo, n, _ := parseIssueRef(ref)
	var raw rawIssue
	if err := c.do(ctx, http.MethodPut, fmt.Sprintf("%s/issues/%d", projectPath(repo), n), map[string]string{"description": body}, &raw); err != nil {
		return domain.ExternalIssue{}, err
	}
	return raw.external(repo), nil
}

// Comment adds a note to a GitLab issue.
func (c *Client) Comment(ctx context.Context, ref, body string) error {
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return fmt.Errorf("gitlab: %q is not a GitLab issue URL", ref)
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/notes", projectPath(repo), n), map[string]string{"body": body}, nil)
}
