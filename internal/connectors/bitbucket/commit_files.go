package bitbucket

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

// CommitFiles writes files as one commit on a new branch cut from base (a
// branch name or a commit) and returns the commit (D169). Bitbucket's multipart
// /src endpoint takes the whole change: files by path, removals as `files`
// fields, and the base commit as `parents` when the branch is new. A branch
// that already exists is domain.ErrBranchExists, never moved.
func (c *Client) CommitFiles(ctx context.Context, repo, branch, base string, files []domain.FileChange, message string) (string, error) {
	if len(files) == 0 {
		return "", errors.New("bitbucket: a commit needs at least one file")
	}
	if _, found, err := c.BranchHead(ctx, repo, branch); err != nil {
		return "", err
	} else if found {
		return "", fmt.Errorf("%w: %s", domain.ErrBranchExists, branch)
	}
	baseSHA, err := c.ResolveRef(ctx, repo, base)
	if err != nil {
		return "", fmt.Errorf("bitbucket: resolve %s@%s: %w", repo, base, err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("branch", branch)
	_ = mw.WriteField("parents", baseSHA)
	_ = mw.WriteField("message", message)
	for _, f := range files {
		path := strings.TrimPrefix(f.Path, "/")
		if f.Delete {
			_ = mw.WriteField("files", path)
			continue
		}
		part, err := mw.CreateFormFile(path, path)
		if err != nil {
			return "", fmt.Errorf("bitbucket: build multipart: %w", err)
		}
		if _, err := part.Write(f.Content); err != nil {
			return "", fmt.Errorf("bitbucket: write multipart: %w", err)
		}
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
		return "", fmt.Errorf("bitbucket: committing to %s returned no commit", branch)
	}
	return sha, nil
}
