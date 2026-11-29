package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/misarescu/frankie/internal/domain"
)

// CreateRelease publishes a GitLab Release at in.SHA, idempotently returning
// its URL if the release already exists for the same commit.
func (c *Client) CreateRelease(ctx context.Context, repo string, in domain.NewProviderRelease) (string, error) {
	if err := in.Validate(); err != nil {
		return "", fmt.Errorf("gitlab: %w", err)
	}
	var existing struct {
		TagName string `json:"tag_name"`
		Commit  struct {
			ID string `json:"id"`
		} `json:"commit"`
		Links struct {
			Self string `json:"self"`
		} `json:"_links"`
	}
	err := c.do(ctx, http.MethodGet, projectPath(repo)+"/releases/"+url.PathEscape(in.Tag), nil, &existing)
	if err == nil {
		if existing.Commit.ID != "" && existing.Commit.ID != in.SHA {
			return "", fmt.Errorf("gitlab: release %s: %w (at %s)", in.Tag, domain.ErrTagTaken, existing.Commit.ID)
		}
		if existing.Links.Self != "" {
			return existing.Links.Self, nil
		}
		return c.webBaseURL + "/" + repo + "/-/releases/" + url.PathEscape(in.Tag), nil
	}
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusNotFound {
		return "", err
	}

	var created struct {
		Links struct {
			Self string `json:"self"`
		} `json:"_links"`
	}
	name := in.Name
	if name == "" {
		name = in.Tag
	}
	if err := c.do(ctx, http.MethodPost, projectPath(repo)+"/releases", map[string]any{
		"tag_name":    in.Tag,
		"ref":         in.SHA,
		"name":        name,
		"description": in.Body,
	}, &created); err != nil {
		return "", err
	}
	if created.Links.Self != "" {
		return created.Links.Self, nil
	}
	return c.webBaseURL + "/" + repo + "/-/releases/" + url.PathEscape(in.Tag), nil
}
