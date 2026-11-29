package gitlab

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

// ReadFile reads path at ref, returning its content and last_commit_id as the
// optimistic-concurrency token in BlobSHA.
func (c *Client) ReadFile(ctx context.Context, repo, path, ref string) (domain.RepoFile, bool, error) {
	var out struct {
		Content      string `json:"content"`
		Encoding     string `json:"encoding"`
		LastCommitID string `json:"last_commit_id"`
		BlobID       string `json:"blob_id"`
	}
	q := url.Values{"ref": {ref}}
	err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/files/"+url.PathEscape(path)+"?"+q.Encode(), nil, &out)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return domain.RepoFile{}, false, nil
	case err != nil:
		return domain.RepoFile{}, false, err
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(out.Content, "\n", ""))
	if err != nil {
		return domain.RepoFile{}, false, fmt.Errorf("gitlab: decode %s: %w", path, err)
	}
	sha := out.LastCommitID
	if sha == "" {
		sha = out.BlobID
	}
	return domain.RepoFile{Content: data, BlobSHA: sha}, true, nil
}

// WriteFile commits content to path on branch using GitLab's commits API with
// last_commit_id optimistic concurrency control.
func (c *Client) WriteFile(ctx context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error) {
	action := map[string]any{
		"action":    "update",
		"file_path": path,
		"content":   base64.StdEncoding.EncodeToString(content),
		"encoding":  "base64",
	}
	if blobSHA == "" {
		action["action"] = "create"
	} else {
		action["last_commit_id"] = blobSHA
	}
	body := map[string]any{
		"branch":         branch,
		"commit_message": message,
		"actions":        []any{action},
	}
	var out struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, projectPath(repo)+"/repository/commits", body, &out)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusConflict ||
		(se.Code == http.StatusBadRequest && (strings.Contains(strings.ToLower(se.Body), "changed") || strings.Contains(strings.ToLower(se.Body), "last_commit_id")))) {
		return "", fmt.Errorf("%w: %s", domain.ErrFileChanged, se.Body)
	}
	if err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", fmt.Errorf("gitlab: writing %s returned no commit", path)
	}
	return out.ID, nil
}

// FileCommits returns the latest commits on branch affecting path.
func (c *Client) FileCommits(ctx context.Context, repo, path, branch string, limit int) ([]domain.Commit, error) {
	q := url.Values{
		"ref_name": {branch},
		"path":     {path},
		"per_page": {fmt.Sprint(min(max(limit, 1), 100))},
	}
	var raw []struct {
		ID        string   `json:"id"`
		Message   string   `json:"message"`
		ParentIDs []string `json:"parent_ids"`
	}
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/commits?"+q.Encode(), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]domain.Commit, 0, len(raw))
	for _, r := range raw {
		cm := domain.Commit{SHA: r.ID, Message: r.Message}
		if len(r.ParentIDs) > 0 {
			cm.ParentSHA = r.ParentIDs[0]
		}
		out = append(out, cm)
	}
	return out, nil
}
