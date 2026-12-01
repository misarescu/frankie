package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

// CommitFiles writes files as one commit on a new branch cut from base (a
// branch name or a commit) and returns the commit (D169). It uses the Git
// Data API, so a change of several files is one commit and the branch appears
// with it: a branch that already exists is domain.ErrBranchExists, never
// moved.
func (c *Client) CommitFiles(ctx context.Context, repo, branch, base string, files []domain.FileChange, message string) (string, error) {
	if len(files) == 0 {
		return "", errors.New("github: a commit needs at least one file")
	}
	baseSHA, err := c.ResolveRef(ctx, repo, base)
	if err != nil {
		return "", fmt.Errorf("github: resolve %s@%s: %w", repo, base, err)
	}
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/git/commits/"+baseSHA, nil, &parent); err != nil {
		return "", err
	}
	entries := make([]map[string]any, len(files))
	for i, f := range files {
		e := map[string]any{"path": f.Path, "mode": "100644", "type": "blob"}
		if f.Delete {
			e["sha"] = nil
		} else {
			e["content"] = string(f.Content)
		}
		entries[i] = e
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/git/trees", map[string]any{"base_tree": parent.Tree.SHA, "tree": entries}, &tree); err != nil {
		return "", err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/git/commits", map[string]any{"message": message, "tree": tree.SHA, "parents": []string{baseSHA}}, &commit); err != nil {
		return "", err
	}
	err = c.do(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusUnprocessableEntity && strings.Contains(se.Body, "already exists") {
		return "", fmt.Errorf("%w: %s", domain.ErrBranchExists, branch)
	}
	if err != nil {
		return "", err
	}
	return commit.SHA, nil
}
