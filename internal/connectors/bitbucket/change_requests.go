package bitbucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

type pullRequest struct {
	ID    int    `json:"id"`
	State string `json:"state"` // OPEN, MERGED, DECLINED, SUPERSEDED
	Links struct {
		HTML struct {
			Href string `json:"href"`
		} `json:"html"`
	} `json:"links"`
	Source struct {
		Branch struct {
			Name string `json:"name"`
		} `json:"branch"`
		Commit struct {
			Hash string `json:"hash"`
		} `json:"commit"`
	} `json:"source"`
	MergeCommit *struct {
		Hash string `json:"hash"`
	} `json:"merge_commit"`
}

func (c *Client) getPR(ctx context.Context, repo string, number int) (pullRequest, error) {
	var pr pullRequest
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repositories/%s/pullrequests/%d", repo, number), nil, &pr)
	return pr, err
}

// OpenPullRequest opens a pull request head -> base or returns an existing open one.
func (c *Client) OpenPullRequest(ctx context.Context, repo, head, base, title, body string) (domain.OpenedChangeRequest, error) {
	var pr pullRequest
	payload := map[string]any{
		"title":       title,
		"description": body,
		"source":      map[string]any{"branch": map[string]string{"name": head}},
		"destination": map[string]any{"branch": map[string]string{"name": base}},
	}
	err := c.do(ctx, http.MethodPost, "/repositories/"+repo+"/pullrequests", payload, &pr)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusBadRequest || se.Code == http.StatusConflict) {
		q := url.Values{
			"state": {"OPEN"},
			"q":     {fmt.Sprintf(`source.branch.name="%s" AND destination.branch.name="%s"`, head, base)},
		}
		var list struct {
			Values []pullRequest `json:"values"`
		}
		if lerr := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/pullrequests?"+q.Encode(), nil, &list); lerr == nil && len(list.Values) > 0 {
			existing := list.Values[0]
			return domain.OpenedChangeRequest{Number: existing.ID, URL: existing.Links.HTML.Href, Head: existing.Source.Commit.Hash}, nil
		}
	}
	if err != nil {
		return domain.OpenedChangeRequest{}, err
	}
	return domain.OpenedChangeRequest{Number: pr.ID, URL: pr.Links.HTML.Href, Head: pr.Source.Commit.Hash}, nil
}

// ChangeRequestStatus reports whether pull request number is open, merged, or closed.
func (c *Client) ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error) {
	pr, err := c.getPR(ctx, repo, number)
	if err != nil {
		return "", err
	}
	switch pr.State {
	case "MERGED":
		return domain.ChangeRequestMerged, nil
	case "DECLINED", "SUPERSEDED":
		return domain.ChangeRequestClosed, nil
	case "OPEN":
		return domain.ChangeRequestOpen, nil
	default:
		return "", fmt.Errorf("bitbucket: pull request %s#%d has unknown state %q", repo, number, pr.State)
	}
}

// MergeChangeRequest merges pull request number after checking that its head
// still matches req.HeadSHA.
func (c *Client) MergeChangeRequest(ctx context.Context, repo string, number int, req domain.MergeRequest) (string, error) {
	if err := req.Validate(); err != nil {
		return "", err
	}
	var strategy string
	switch req.Method {
	case domain.MergeSquash:
		strategy = "squash"
	case domain.MergeCommit:
		strategy = "merge_commit"
	case domain.MergeRebase:
		return "", fmt.Errorf("bitbucket: merge method %q is not supported", req.Method)
	default:
		return "", fmt.Errorf("bitbucket: unknown merge method %q", req.Method)
	}

	pr, err := c.getPR(ctx, repo, number)
	if err != nil {
		return "", err
	}
	if pr.State == "MERGED" {
		if matchesHead(pr.Source.Commit.Hash, req.HeadSHA) && pr.MergeCommit != nil && pr.MergeCommit.Hash != "" {
			return pr.MergeCommit.Hash, nil
		}
		return "", fmt.Errorf("bitbucket: merge %s#%d: %w", repo, number, domain.ErrHeadMoved)
	}
	if pr.State != "OPEN" {
		return "", fmt.Errorf("bitbucket: merge %s#%d: %w (state=%s)", repo, number, domain.ErrNotMergeable, pr.State)
	}
	if !matchesHead(pr.Source.Commit.Hash, req.HeadSHA) {
		return "", fmt.Errorf("bitbucket: merge %s#%d: %w (at %s)", repo, number, domain.ErrHeadMoved, pr.Source.Commit.Hash)
	}

	body := map[string]any{"merge_strategy": strategy}
	if req.Title != "" {
		msg := req.Title
		if req.Message != "" {
			msg += "\n\n" + req.Message
		}
		body["message"] = msg
	}
	var merged pullRequest
	err = c.do(ctx, http.MethodPost, fmt.Sprintf("/repositories/%s/pullrequests/%d/merge", repo, number), body, &merged)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusConflict || se.Code == http.StatusBadRequest || se.Code == http.StatusUnprocessableEntity) {
		return "", fmt.Errorf("bitbucket: merge %s#%d: %w: %s", repo, number, domain.ErrNotMergeable, se.Body)
	}
	if err != nil {
		return "", err
	}
	if merged.MergeCommit != nil && merged.MergeCommit.Hash != "" {
		return merged.MergeCommit.Hash, nil
	}
	return merged.Source.Commit.Hash, nil
}

func matchesHead(got, want string) bool {
	if got == "" || want == "" {
		return false
	}
	return strings.HasPrefix(want, got) || strings.HasPrefix(got, want)
}

// CloseChangeRequest declines pull request number, optionally leaving a comment.
func (c *Client) CloseChangeRequest(ctx context.Context, repo string, number int, comment string) error {
	pr, err := c.getPR(ctx, repo, number)
	if err != nil {
		return err
	}
	if pr.State == "MERGED" {
		return fmt.Errorf("bitbucket: close %s#%d: already merged", repo, number)
	}
	if pr.State == "DECLINED" || pr.State == "SUPERSEDED" {
		return nil
	}
	if comment != "" {
		payload := map[string]any{"content": map[string]string{"raw": comment}}
		if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repositories/%s/pullrequests/%d/comments", repo, number), payload, nil); err != nil {
			return err
		}
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repositories/%s/pullrequests/%d/decline", repo, number), nil, nil)
}

// ListOpenChangeRequests is not supported: Bitbucket is deferred (M12), so
// preview checks of change requests no run opened do not apply to it (D158).
func (c *Client) ListOpenChangeRequests(context.Context, string) ([]domain.OpenChangeRequest, error) {
	return nil, fmt.Errorf("bitbucket: list open pull requests: %w", domain.ErrProviderUnsupported)
}

// SetCommitStatus is not supported; see ListOpenChangeRequests.
func (c *Client) SetCommitStatus(context.Context, string, string, string, domain.CheckState, string, string) error {
	return fmt.Errorf("bitbucket: set a commit status: %w", domain.ErrProviderUnsupported)
}

// CommitStatus reads Bitbucket commit build statuses for sha.
func (c *Client) CommitStatus(ctx context.Context, repo, sha string) (domain.CommitStatus, error) {
	var resp struct {
		Values []struct {
			Key         string `json:"key"`
			Name        string `json:"name"`
			State       string `json:"state"` // SUCCESSFUL, INPROGRESS, FAILED, STOPPED
			Description string `json:"description"`
			URL         string `json:"url"`
		} `json:"values"`
	}
	if err := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/commit/"+url.PathEscape(sha)+"/statuses?pagelen=100", nil, &resp); err != nil {
		return domain.CommitStatus{}, err
	}
	checks := make([]domain.Check, 0, len(resp.Values))
	for _, s := range resp.Values {
		name := s.Name
		if name == "" {
			name = s.Key
		}
		checks = append(checks, domain.Check{
			Name:    name,
			State:   bitbucketCheckState(s.State),
			URL:     s.URL,
			Summary: s.Description,
		})
	}
	return domain.CommitStatus{SHA: sha, State: domain.CombineChecks(checks), Checks: checks}, nil
}

func bitbucketCheckState(s string) domain.CheckState {
	switch s {
	case "SUCCESSFUL":
		return domain.CheckSuccess
	case "INPROGRESS":
		return domain.CheckPending
	default:
		return domain.CheckFailure
	}
}

// CheckLog returns empty because Bitbucket Cloud commit statuses do not expose
// downloadable raw build logs through the status API.
func (c *Client) CheckLog(_ context.Context, _ string, _ domain.Check, _ domain.CILogLimits) (string, error) {
	return "", nil
}
