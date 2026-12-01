package bitbucket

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
	ID      int    `json:"id"`
	Title   string `json:"title"`
	State   string `json:"state"` // new, open, resolved, on hold, invalid, duplicate, wontfix, closed
	Kind    string `json:"kind"`  // bug, enhancement, proposal, task
	Content struct {
		Raw string `json:"raw"`
	} `json:"content"`
	Component *struct {
		Name string `json:"name"`
	} `json:"component"`
	Reporter *struct {
		Nickname    string `json:"nickname"`
		DisplayName string `json:"display_name"`
	} `json:"reporter"`
	Links struct {
		HTML struct {
			Href string `json:"href"`
		} `json:"html"`
	} `json:"links"`
}

func (r rawIssue) external(fallbackRepo string) domain.ExternalIssue {
	repo, _, ok := parseIssueRef(r.Links.HTML.Href)
	if !ok {
		repo = fallbackRepo
	}
	var author string
	if r.Reporter != nil {
		author = r.Reporter.Nickname
		if author == "" {
			author = r.Reporter.DisplayName
		}
	}
	var labels []string
	if r.Kind != "" {
		labels = append(labels, r.Kind)
	}
	if r.Component != nil && r.Component.Name != "" {
		labels = append(labels, r.Component.Name)
	}
	open := r.State == "new" || r.State == "open" || r.State == "on hold"
	return domain.ExternalIssue{
		Ref:        r.Links.HTML.Href,
		Repo:       repo,
		Number:     r.ID,
		Title:      r.Title,
		Body:       r.Content.Raw,
		Author:     author,
		Labels:     labels,
		SourceType: r.Kind,
		Open:       open,
	}
}

func parseIssueRef(ref string) (repo string, number int, ok bool) {
	u, err := url.Parse(strings.TrimSpace(ref))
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

// ListLabeledIssues returns open issues in repo matching label via Bitbucket's
// kind, component, or "#<label>" body tag (Bitbucket Cloud has no multi-label field).
func (c *Client) ListLabeledIssues(ctx context.Context, repo, label string) ([]domain.ExternalIssue, error) {
	q := url.Values{
		"q":       {`state="new" OR state="open" OR state="on hold"`},
		"pagelen": {"100"},
	}
	var resp struct {
		Values []rawIssue `json:"values"`
	}
	if err := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/issues?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(label))
	var out []domain.ExternalIssue
	for _, r := range resp.Values {
		ext := r.external(repo)
		if want == "" || matchesLabel(r, want) {
			if want != "" {
				ext.Labels = append(ext.Labels, label)
			}
			out = append(out, ext)
		}
	}
	return out, nil
}

func matchesLabel(r rawIssue, want string) bool {
	if strings.EqualFold(r.Kind, want) {
		return true
	}
	if r.Component != nil && strings.EqualFold(r.Component.Name, want) {
		return true
	}
	return strings.Contains(strings.ToLower(r.Content.Raw), "#"+want)
}

// SubIssues returns nil because Bitbucket Cloud has no sub-issues API.
func (c *Client) SubIssues(_ context.Context, _ string, _ int) ([]domain.ExternalIssue, error) {
	return nil, nil
}

// BlockedBy returns nil because Bitbucket Cloud has no issue-blocker API.
func (c *Client) BlockedBy(_ context.Context, _ string, _ int) ([]domain.ExternalIssue, error) {
	return nil, nil
}

// Get fetches one Bitbucket issue by its web URL.
func (c *Client) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return domain.ExternalIssue{}, fmt.Errorf("bitbucket: %q is not a Bitbucket issue URL", ref)
	}
	var raw rawIssue
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repositories/%s/issues/%d", repo, n), nil, &raw); err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusGone) {
			return domain.ExternalIssue{}, fmt.Errorf("%w: %s: %w", domain.ErrExternalIssueGone, ref, err)
		}
		return domain.ExternalIssue{}, err
	}
	return raw.external(repo), nil
}

// UpdateStatus mirrors merged/released (resolved) or canceled (wontfix).
func (c *Client) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	var state string
	switch status {
	case domain.IssueMerged, domain.IssueReleased:
		state = "resolved"
	case domain.IssueCanceled:
		state = "wontfix"
	default:
		return nil
	}
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return fmt.Errorf("bitbucket: %q is not a Bitbucket issue URL", ref)
	}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/repositories/%s/issues/%d", repo, n), map[string]string{"state": state}, nil)
}

// CreateIssue opens an issue in repo's Bitbucket issue tracker.
func (c *Client) CreateIssue(ctx context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if err := in.Validate(); err != nil {
		return domain.ExternalIssue{}, fmt.Errorf("bitbucket: %w", err)
	}
	if in.HasRelations() {
		return domain.ExternalIssue{}, fmt.Errorf("bitbucket: %w: Bitbucket issues have no parent or blockers", domain.ErrIssueRelationUnsupported)
	}
	kind := "task"
	for _, l := range in.WithTypeLabel() {
		if strings.EqualFold(l, "bug") {
			kind = "bug"
			break
		}
	}
	body := map[string]any{
		"title":   in.Title,
		"kind":    kind,
		"content": map[string]string{"raw": in.Body},
	}
	var raw rawIssue
	if err := c.do(ctx, http.MethodPost, "/repositories/"+repo+"/issues", body, &raw); err != nil {
		return domain.ExternalIssue{}, err
	}
	return raw.external(repo), nil
}

// UpdateIssueBody is not supported: D153 gives Bitbucket no body update (its
// issue tracker is deferred, D150).
func (c *Client) UpdateIssueBody(_ context.Context, _, _ string, _ time.Time) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{}, fmt.Errorf("bitbucket: %w", domain.ErrBodyUpdateUnsupported)
}

// Comment adds a comment to a Bitbucket issue.
func (c *Client) Comment(ctx context.Context, ref, body string) error {
	repo, n, ok := parseIssueRef(ref)
	if !ok {
		return fmt.Errorf("bitbucket: %q is not a Bitbucket issue URL", ref)
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repositories/%s/issues/%d/comments", repo, n),
		map[string]any{"content": map[string]string{"raw": body}}, nil)
}
