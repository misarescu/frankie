package bitbucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/misarescu/frankie/internal/domain"
)

// CreateRelease publishes an annotated git tag on Bitbucket (Bitbucket Cloud
// has no native Releases object). Retries for the same SHA are idempotent;
// a tag already pointing to a different commit returns domain.ErrTagTaken.
func (c *Client) CreateRelease(ctx context.Context, repo string, in domain.NewProviderRelease) (string, error) {
	if err := in.Validate(); err != nil {
		return "", fmt.Errorf("bitbucket: %w", err)
	}
	var existing struct {
		Name   string `json:"name"`
		Target struct {
			Hash string `json:"hash"`
		} `json:"target"`
		Links struct {
			HTML struct {
				Href string `json:"href"`
			} `json:"html"`
		} `json:"links"`
	}
	err := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/refs/tags/"+url.PathEscape(in.Tag), nil, &existing)
	if err == nil {
		if existing.Target.Hash != "" && existing.Target.Hash != in.SHA {
			return "", fmt.Errorf("bitbucket: tag %s: %w (at %s)", in.Tag, domain.ErrTagTaken, existing.Target.Hash)
		}
		if existing.Links.HTML.Href != "" {
			return existing.Links.HTML.Href, nil
		}
		return c.webBaseURL + "/" + repo + "/src/" + url.PathEscape(in.Tag), nil
	}
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusNotFound {
		return "", err
	}

	var created struct {
		Links struct {
			HTML struct {
				Href string `json:"href"`
			} `json:"html"`
		} `json:"links"`
	}
	payload := map[string]any{
		"name":    in.Tag,
		"message": in.Body,
		"target":  map[string]string{"hash": in.SHA},
	}
	if err := c.do(ctx, http.MethodPost, "/repositories/"+repo+"/refs/tags", payload, &created); err != nil {
		return "", err
	}
	if created.Links.HTML.Href != "" {
		return created.Links.HTML.Href, nil
	}
	return c.webBaseURL + "/" + repo + "/src/" + url.PathEscape(in.Tag), nil
}
