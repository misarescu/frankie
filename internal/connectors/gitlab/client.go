// Package gitlab implements the GitLab REST v4 connector (M11).
// GitLab specifics stay here; the domain never sees them (invariant 7).
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors/transient"
	"github.com/misarescu/frankie/internal/domain"
)

// Client is a GitLab REST API v4 client implementing connectors.Provider.
type Client struct {
	webBaseURL string
	apiBaseURL string
	token      string
	http       *http.Client
	// retry bounds the waiting out of a transient error (see send).
	retry transient.Policy
}

// NewClient returns a GitLab client. webBaseURL defaults to https://gitlab.com
// and apiBaseURL defaults to <webBaseURL>/api/v4.
func NewClient(token, webBaseURL, apiBaseURL string) *Client {
	web := strings.TrimRight(strings.TrimSpace(webBaseURL), "/")
	if web == "" {
		web = "https://gitlab.com"
	}
	api := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if api == "" {
		api = web + "/api/v4"
	}
	return &Client{
		webBaseURL: web,
		apiBaseURL: api,
		token:      token,
		http:       &http.Client{Timeout: 30 * time.Second},
	}
}

// StatusError is a non-2xx GitLab API response.
type StatusError struct {
	Code   int
	Body   string
	Header http.Header
}

func (e *StatusError) Error() string   { return fmt.Sprintf("gitlab: status %d: %s", e.Code, e.Body) }
func (e *StatusError) StatusCode() int { return e.Code }

// ProviderKind returns domain.GitProviderGitLab.
func (c *Client) ProviderKind() domain.GitProviderKind { return domain.GitProviderGitLab }

// CommitURL returns the GitLab web URL for a commit.
func (c *Client) CommitURL(repo, sha string) string {
	return c.webBaseURL + "/" + strings.TrimPrefix(repo, "/") + "/-/commit/" + sha
}

// Authorizer authenticates git-over-HTTPS traffic to GitLab using oauth2:<token>.
func (c *Client) Authorizer(_ context.Context) (func(*http.Request), error) {
	if c.token == "" {
		return nil, nil
	}
	tok := c.token
	return func(r *http.Request) {
		r.SetBasicAuth("oauth2", tok)
	}, nil
}

// TestConnection verifies credentials against GitLab's /user endpoint.
func (c *Client) TestConnection(ctx context.Context) (string, error) {
	var user struct {
		Username string `json:"username"`
	}
	if err := c.do(ctx, http.MethodGet, "/user", nil, &user); err != nil {
		return "", err
	}
	if user.Username == "" {
		return "Authenticated to GitLab", nil
	}
	return "Authenticated as " + user.Username, nil
}

// ListRepositories returns GitLab projects accessible to the authenticated token.
func (c *Client) ListRepositories(ctx context.Context) ([]domain.RemoteRepository, error) {
	type rawProject struct {
		PathWithNamespace string `json:"path_with_namespace"`
		HTTPURLToRepo     string `json:"http_url_to_repo"`
		DefaultBranch     string `json:"default_branch"`
		Visibility        string `json:"visibility"`
		Description       string `json:"description"`
	}
	var out []domain.RemoteRepository
	for page := 1; page <= 5; page++ {
		var batch []rawProject
		path := fmt.Sprintf("/projects?membership=true&simple=true&per_page=100&order_by=last_activity_at&page=%d", page)
		if err := c.do(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return nil, err
		}
		for _, p := range batch {
			if p.PathWithNamespace == "" {
				continue
			}
			branch := p.DefaultBranch
			if branch == "" {
				branch = "main"
			}
			out = append(out, domain.RemoteRepository{
				FullName:      p.PathWithNamespace,
				CloneURL:      p.HTTPURLToRepo,
				DefaultBranch: branch,
				Private:       p.Visibility != "public",
				Description:   p.Description,
			})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func projectPath(repo string) string {
	return "/projects/" + url.PathEscape(strings.Trim(repo, "/"))
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	data, err := c.send(ctx, method, path, body)
	if err != nil {
		return err
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("gitlab: decode %s: %w", path, err)
		}
	}
	return nil
}

// send performs a request and returns the body of a 2xx response. A
// transient failure is waited out (transient): any request is repeated after a
// rate limit or a connection that never reached GitLab, and one that is safe
// to send twice (GET, PUT, DELETE) after a 500, 502, 503, 504 or a dropped
// connection. A POST that may have run is never repeated here; a caller that
// can tell whether it did repeats it (OpenPullRequest). PUT merge is
// repeatable because it carries the head SHA it expects and
// MergeChangeRequest reads the merge request again when GitLab then refuses.
func (c *Client) send(ctx context.Context, method, path string, body any) ([]byte, error) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("gitlab: encode: %w", err)
		}
	}
	backoff := c.retry.Begin(ctx, transient.IsWrite(method))
	for {
		data, err := c.sendOnce(ctx, method, path, raw)
		if err == nil {
			return data, nil
		}
		d, again := c.classify(method, err)
		if !again || !backoff.Wait(ctx, d) {
			return nil, err
		}
	}
}

// classify says whether err of a request with method is worth repeating.
func (c *Client) classify(method string, err error) (transient.Decision, bool) {
	var se *StatusError
	if errors.As(err, &se) {
		return transient.ClassifyStatus(method, se.Code, se.Header, se.Body)
	}
	return transient.ClassifyTransport(method, err)
}

func (c *Client) sendOnce(ctx context.Context, method, path string, raw []byte) ([]byte, error) {
	var rdr io.Reader
	if raw != nil {
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiBaseURL+path, rdr)
	if err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	if c.token != "" {
		req.Header.Set("PRIVATE-TOKEN", c.token)
	}
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gitlab: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return nil, &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data)), Header: resp.Header}
	}
	return data, nil
}

// ResolveRef resolves a branch, tag, or SHA to its commit SHA.
func (c *Client) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	var commit struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/commits/"+url.PathEscape(ref), nil, &commit); err != nil {
		return "", err
	}
	if commit.ID == "" {
		return "", fmt.Errorf("gitlab: empty SHA for %s@%s", repo, ref)
	}
	return commit.ID, nil
}

// BranchHead returns the head commit SHA of branch; found is false if absent.
func (c *Client) BranchHead(ctx context.Context, repo, branch string) (string, bool, error) {
	var out struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/branches/"+url.PathEscape(branch), nil, &out)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return "", false, nil
	case err != nil:
		return "", false, err
	case out.Commit.ID == "":
		return "", false, fmt.Errorf("gitlab: branch %s of %s has no commit", branch, repo)
	}
	return out.Commit.ID, true, nil
}

// FileAt returns the raw bytes of path in repo at ref.
func (c *Client) FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	q := url.Values{"ref": {ref}}
	data, err := c.send(ctx, http.MethodGet, projectPath(repo)+"/repository/files/"+url.PathEscape(path)+"/raw?"+q.Encode(), nil)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return data, true, nil
}

// Compare lists files changed between base and head (base...head).
func (c *Client) Compare(ctx context.Context, repo, base, head string) ([]domain.ChangedFile, bool, error) {
	q := url.Values{"from": {base}, "to": {head}, "straight": {"false"}}
	var resp struct {
		CompareOverflow bool `json:"compare_overflow"`
		Diffs           []struct {
			OldPath     string `json:"old_path"`
			NewPath     string `json:"new_path"`
			NewFile     bool   `json:"new_file"`
			RenamedFile bool   `json:"renamed_file"`
			DeletedFile bool   `json:"deleted_file"`
			Diff        string `json:"diff"`
		} `json:"diffs"`
	}
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/compare?"+q.Encode(), nil, &resp); err != nil {
		return nil, false, fmt.Errorf("gitlab: compare %s...%s: %w", base, head, err)
	}
	files := make([]domain.ChangedFile, 0, len(resp.Diffs))
	for _, d := range resp.Diffs {
		status := "modified"
		filename := d.NewPath
		prev := ""
		switch {
		case d.NewFile:
			status = "added"
		case d.DeletedFile:
			status = "removed"
			if filename == "" {
				filename = d.OldPath
			}
		case d.RenamedFile:
			status = "renamed"
			prev = d.OldPath
		}
		files = append(files, domain.ChangedFile{
			Filename:         filename,
			PreviousFilename: prev,
			Status:           status,
			Patch:            d.Diff,
		})
	}
	return files, !resp.CompareOverflow, nil
}

// ListFiles lists all blob paths in repo at sha.
func (c *Client) ListFiles(ctx context.Context, repo, sha string) ([]string, bool, error) {
	var paths []string
	const maxPages = 50
	for page := 1; page <= maxPages; page++ {
		q := url.Values{
			"ref":       {sha},
			"recursive": {"true"},
			"per_page":  {"100"},
			"page":      {fmt.Sprint(page)},
		}
		var entries []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/tree?"+q.Encode(), nil, &entries); err != nil {
			return nil, false, fmt.Errorf("gitlab: list files of %s@%s: %w", repo, sha, err)
		}
		for _, e := range entries {
			if e.Type == "blob" {
				paths = append(paths, e.Path)
			}
		}
		if len(entries) < 100 {
			return paths, true, nil
		}
	}
	return paths, false, nil
}
