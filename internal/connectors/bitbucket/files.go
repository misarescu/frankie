package bitbucket

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

// ReadFile reads path at ref and records the latest commit touching path in BlobSHA.
func (c *Client) ReadFile(ctx context.Context, repo, path, ref string) (domain.RepoFile, bool, error) {
	data, found, err := c.FileAt(ctx, repo, path, ref)
	if err != nil || !found {
		return domain.RepoFile{}, found, err
	}
	var blobSHA string
	if commits, err := c.FileCommits(ctx, repo, path, ref, 1); err == nil && len(commits) > 0 {
		blobSHA = commits[0].SHA
	}
	return domain.RepoFile{Content: data, BlobSHA: blobSHA}, true, nil
}

// WriteFile commits content to path on branch via Bitbucket's multipart /src endpoint.
func (c *Client) WriteFile(ctx context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error) {
	if blobSHA != "" {
		if commits, err := c.FileCommits(ctx, repo, path, branch, 1); err == nil && len(commits) > 0 && commits[0].SHA != blobSHA {
			return "", fmt.Errorf("%w: file %s moved to %s", domain.ErrFileChanged, path, commits[0].SHA)
		}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("branch", branch)
	_ = mw.WriteField("message", message)
	part, err := mw.CreateFormFile(strings.TrimPrefix(path, "/"), strings.TrimPrefix(path, "/"))
	if err != nil {
		return "", fmt.Errorf("bitbucket: build multipart: %w", err)
	}
	if _, err := part.Write(content); err != nil {
		return "", fmt.Errorf("bitbucket: write multipart: %w", err)
	}
	if err := mw.Close(); err != nil {
		return "", fmt.Errorf("bitbucket: close multipart: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBaseURL+"/repositories/"+repo+"/src", &buf)
	if err != nil {
		return "", fmt.Errorf("bitbucket: %w", err)
	}
	c.setAuth(req)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("bitbucket: POST /src: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(respBody))}
	}
	sha, found, err := c.BranchHead(ctx, repo, branch)
	if err != nil {
		return "", err
	}
	if !found || sha == "" {
		return "", fmt.Errorf("bitbucket: writing %s returned no commit on %s", path, branch)
	}
	return sha, nil
}

// FileCommits returns the latest commits on branch affecting path.
func (c *Client) FileCommits(ctx context.Context, repo, path, branch string, limit int) ([]domain.Commit, error) {
	q := url.Values{
		"path":    {strings.TrimPrefix(path, "/")},
		"pagelen": {fmt.Sprint(min(max(limit, 1), 100))},
	}
	var resp struct {
		Values []struct {
			Hash    string `json:"hash"`
			Message string `json:"message"`
			Parents []struct {
				Hash string `json:"hash"`
			} `json:"parents"`
		} `json:"values"`
	}
	if err := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/commits/"+url.PathEscape(branch)+"?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	out := make([]domain.Commit, 0, len(resp.Values))
	for _, r := range resp.Values {
		cm := domain.Commit{SHA: r.Hash, Message: r.Message}
		if len(r.Parents) > 0 {
			cm.ParentSHA = r.Parents[0].Hash
		}
		out = append(out, cm)
	}
	return out, nil
}
