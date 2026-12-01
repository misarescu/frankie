package gitlab

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

var fullSHARE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// CommitFiles writes files as one commit on a new branch cut from base (a
// branch name or a commit) and returns the commit (D169). GitLab's commits API
// takes the whole change in one call; it needs to be told whether each file is
// created or updated, which the base says. A branch that already exists is
// domain.ErrBranchExists, never moved.
func (c *Client) CommitFiles(ctx context.Context, repo, branch, base string, files []domain.FileChange, message string) (string, error) {
	if len(files) == 0 {
		return "", errors.New("gitlab: a commit needs at least one file")
	}
	actions := make([]map[string]any, len(files))
	for i, f := range files {
		a := map[string]any{"file_path": f.Path}
		switch {
		case f.Delete:
			a["action"] = "delete"
		default:
			_, found, err := c.FileAt(ctx, repo, f.Path, base)
			if err != nil {
				return "", err
			}
			a["action"] = "create"
			if found {
				a["action"] = "update"
			}
			a["content"] = base64.StdEncoding.EncodeToString(f.Content)
			a["encoding"] = "base64"
		}
		actions[i] = a
	}
	body := map[string]any{"branch": branch, "commit_message": message, "actions": actions}
	if fullSHARE.MatchString(base) {
		body["start_sha"] = base
	} else {
		body["start_branch"] = base
	}
	var out struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, projectPath(repo)+"/repository/commits", body, &out)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest && strings.Contains(strings.ToLower(se.Body), "already exists") {
		return "", fmt.Errorf("%w: %s", domain.ErrBranchExists, branch)
	}
	if err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", fmt.Errorf("gitlab: committing to %s returned no commit", branch)
	}
	return out.ID, nil
}
