package github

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

// Client is a GitHub REST client implementing connectors.Provider.
type Client struct {
	baseURL    string
	webBaseURL string
	token      string
	appSource  *appTokenSource
	http       *http.Client
	// retry bounds the waiting out of a transient error (see send).
	retry transient.Policy
}

// NewClient returns a client for api.github.com (or baseURL, for tests).
func NewClient(token, baseURL string) *Client {
	return NewClientWithWebURL(token, "", baseURL)
}

// NewClientWithWebURL returns a token-authenticated GitHub client for
// github.com or GitHub Enterprise Server (webBaseURL, optional apiBaseURL).
func NewClientWithWebURL(token, webBaseURL, apiBaseURL string) *Client {
	web, api := resolveGitHubURLs(webBaseURL, apiBaseURL)
	return &Client{
		baseURL:    api,
		webBaseURL: web,
		token:      token,
		http:       &http.Client{Timeout: 30 * time.Second},
	}
}

// NewAppClient returns a GitHub App installation client.
func NewAppClient(appID, installationID int64, privateKeyPEM []byte, webBaseURL, apiBaseURL string) (*Client, error) {
	web, api := resolveGitHubURLs(webBaseURL, apiBaseURL)
	hc := &http.Client{Timeout: 30 * time.Second}
	src, err := newAppTokenSource(appID, installationID, privateKeyPEM, api, hc)
	if err != nil {
		return nil, err
	}
	return &Client{
		baseURL:    api,
		webBaseURL: web,
		appSource:  src,
		http:       hc,
	}, nil
}

func resolveGitHubURLs(webBaseURL, apiBaseURL string) (web, api string) {
	web = strings.TrimRight(strings.TrimSpace(webBaseURL), "/")
	if web == "" {
		web = "https://github.com"
	}
	api = strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if api == "" {
		if strings.EqualFold(web, "https://github.com") {
			api = "https://api.github.com"
		} else {
			// GitHub Enterprise Server exposes its REST API at <host>/api/v3.
			api = web + "/api/v3"
		}
	}
	return web, api
}

// ProviderKind returns domain.GitProviderGitHub.
func (c *Client) ProviderKind() domain.GitProviderKind { return domain.GitProviderGitHub }

// CommitURL returns the web URL for a commit on GitHub.
func (c *Client) CommitURL(repo, sha string) string {
	return c.webBaseURL + "/" + strings.TrimPrefix(repo, "/") + "/commit/" + sha
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	if c.appSource != nil {
		return c.appSource.Token(ctx)
	}
	return c.token, nil
}

// Authorizer returns an HTTP request authorizer for git-over-HTTPS traffic.
func (c *Client) Authorizer(ctx context.Context) (func(*http.Request), error) {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	if tok == "" {
		return nil, nil
	}
	return TokenAuthorizer(tok), nil
}

// TestConnection verifies credentials against GitHub and returns a summary.
func (c *Client) TestConnection(ctx context.Context) (string, error) {
	if c.appSource != nil {
		var resp struct {
			TotalCount int `json:"total_count"`
		}
		if err := c.do(ctx, http.MethodGet, "/installation/repositories?per_page=1", nil, &resp); err != nil {
			return "", err
		}
		return fmt.Sprintf("GitHub App installation %d (%d accessible repositories)", c.appSource.installationID, resp.TotalCount), nil
	}
	var user struct {
		Login string `json:"login"`
	}
	if err := c.do(ctx, http.MethodGet, "/user", nil, &user); err != nil {
		return "", err
	}
	if user.Login == "" {
		return "Authenticated to GitHub", nil
	}
	return "Authenticated as " + user.Login, nil
}

// ListRepositories returns repositories accessible to this GitHub connection.
func (c *Client) ListRepositories(ctx context.Context) ([]domain.RemoteRepository, error) {
	type rawRepo struct {
		FullName      string `json:"full_name"`
		CloneURL      string `json:"clone_url"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
		Description   string `json:"description"`
	}
	var out []domain.RemoteRepository
	const maxPages = 5
	for page := 1; page <= maxPages; page++ {
		var batch []rawRepo
		if c.appSource != nil {
			var resp struct {
				Repositories []rawRepo `json:"repositories"`
			}
			if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), nil, &resp); err != nil {
				return nil, err
			}
			batch = resp.Repositories
		} else {
			if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/user/repos?per_page=100&sort=updated&page=%d", page), nil, &batch); err != nil {
				return nil, err
			}
		}
		for _, r := range batch {
			if r.FullName == "" {
				continue
			}
			branch := r.DefaultBranch
			if branch == "" {
				branch = "main"
			}
			out = append(out, domain.RemoteRepository{
				FullName:      r.FullName,
				CloneURL:      r.CloneURL,
				DefaultBranch: branch,
				Private:       r.Private,
				Description:   r.Description,
			})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// PullRequest is an opened pull request (alias of domain.OpenedChangeRequest).
type PullRequest = domain.OpenedChangeRequest

// OpenPullRequest opens head -> base, or returns the open PR that already exists
// for head (so retried Activities do not fail). Creating is not repeatable
// blindly: after a 5xx or a dropped connection, which may have created the PR,
// it waits, looks for the open PR of head and sends the creation again only if
// there is none.
func (c *Client) OpenPullRequest(ctx context.Context, repo, head, base, title, body string) (PullRequest, error) {
	var pr struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	backoff := c.retry.Begin(ctx, true)
	for {
		err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/pulls",
			map[string]any{"title": title, "head": head, "base": base, "body": body, "maintainer_can_modify": true}, &pr)
		var se *StatusError
		if errors.As(err, &se) && se.Code == http.StatusUnprocessableEntity && strings.Contains(se.Body, "already exists") {
			return c.existingPullRequest(ctx, repo, head, "reported as existing but not found")
		}
		if err == nil {
			return PullRequest{Number: pr.Number, URL: pr.HTMLURL, Head: pr.Head.SHA}, nil
		}
		// A failure send did not wait out for a POST, but would for a PUT, may
		// have created the PR.
		_, waitedOut := c.classify(http.MethodPost, err)
		d, maybeRan := c.classify(http.MethodPut, err)
		if waitedOut || !maybeRan || !backoff.Wait(ctx, d) {
			return PullRequest{}, err
		}
		if existing, found, lerr := c.openPullRequestOf(ctx, repo, head); lerr == nil && found {
			return existing, nil
		}
	}
}

func (c *Client) existingPullRequest(ctx context.Context, repo, head, missing string) (PullRequest, error) {
	pr, found, err := c.openPullRequestOf(ctx, repo, head)
	if err != nil {
		return PullRequest{}, err
	}
	if !found {
		return PullRequest{}, fmt.Errorf("github: PR for %s %s", head, missing)
	}
	return pr, nil
}

// openPullRequestOf finds the open PR whose head is branch head of repo.
func (c *Client) openPullRequestOf(ctx context.Context, repo, head string) (PullRequest, bool, error) {
	owner, _, _ := strings.Cut(repo, "/")
	var existing []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	q := url.Values{"state": {"open"}, "head": {owner + ":" + head}}
	if err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/pulls?"+q.Encode(), nil, &existing); err != nil {
		return PullRequest{}, false, err
	}
	if len(existing) == 0 {
		return PullRequest{}, false, nil
	}
	return PullRequest{Number: existing[0].Number, URL: existing[0].HTMLURL, Head: existing[0].Head.SHA}, true, nil
}

// StatusError is a non-2xx GitHub response.
type StatusError struct {
	Code   int
	Body   string
	Header http.Header
}

func (e *StatusError) Error() string   { return fmt.Sprintf("github: status %d: %s", e.Code, e.Body) }
func (e *StatusError) StatusCode() int { return e.Code }

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	data, err := c.send(ctx, method, path, "application/vnd.github+json", body)
	if err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("github: decode %s: %w", path, err)
		}
	}
	return nil
}

// send performs a request and returns the body of a 2xx response. A
// transient failure is waited out (transient): any request is repeated after a
// rate limit or a connection that never reached GitHub, and one that is safe
// to send twice (GET, PUT, DELETE) after a 500, 502, 503, 504 or a dropped
// connection. A POST or PATCH that may have run is never repeated here; a
// caller that can tell whether it did repeats it (OpenPullRequest). PUT merge
// is repeatable because the merge carries the head SHA it expects and
// MergeChangeRequest reads the pull request again when GitHub then answers
// that it is not mergeable.
func (c *Client) send(ctx context.Context, method, path, accept string, body any) ([]byte, error) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("github: encode: %w", err)
		}
	}
	backoff := c.retry.Begin(ctx, transient.IsWrite(method))
	for {
		data, err := c.sendOnce(ctx, method, path, accept, raw)
		if err == nil {
			return data, nil
		}
		d, again := c.classify(method, err)
		if !again || !backoff.Wait(ctx, d) {
			return data, err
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

// stream GETs path and hands a 2xx response's body to read, unbuffered, for
// a body too large to read whole, such as a job's log. GitHub answers such a
// request with a redirect to storage; the redirect is followed without the
// token, which is for GitHub only.
func (c *Client) stream(ctx context.Context, path string, read func(io.Reader) error) error {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	noFollow := *c.http
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		return fmt.Errorf("github: GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if loc, err := resp.Location(); err == nil && resp.StatusCode/100 == 3 {
		_ = resp.Body.Close()
		redirected, err := http.NewRequestWithContext(ctx, http.MethodGet, loc.String(), nil)
		if err != nil {
			return fmt.Errorf("github: %w", err)
		}
		if resp, err = noFollow.Do(redirected); err != nil {
			return fmt.Errorf("github: GET %s: %w", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
	}
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	return read(resp.Body)
}

func (c *Client) sendOnce(ctx context.Context, method, path, accept string, raw []byte) ([]byte, error) {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	var rdr io.Reader
	if raw != nil {
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return nil, &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data)), Header: resp.Header}
	}
	return data, nil
}

// ChangeRequestStatus reports whether pull request number of repo is open,
// merged or closed without merging (D61).
func (c *Client) ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error) {
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil, &pr); err != nil {
		return "", err
	}
	switch {
	case pr.Merged:
		return domain.ChangeRequestMerged, nil
	case pr.State == "closed":
		return domain.ChangeRequestClosed, nil
	case pr.State == "open":
		return domain.ChangeRequestOpen, nil
	}
	return "", fmt.Errorf("github: pull request %s#%d has unknown state %q", repo, number, pr.State)
}

// ResolveRef returns the commit SHA a branch, tag or SHA of repo points to now.
func (c *Client) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	data, err := c.send(ctx, http.MethodGet, "/repos/"+repo+"/commits/"+url.PathEscape(ref), "application/vnd.github.sha", nil)
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(data))
	if sha == "" {
		return "", fmt.Errorf("github: empty SHA for %s@%s", repo, ref)
	}
	return sha, nil
}

// FileAt returns the content of path in repo at ref. found is false when the
// file does not exist at that ref.
func (c *Client) FileAt(ctx context.Context, repo, path, ref string) (content []byte, found bool, err error) {
	q := url.Values{"ref": {ref}}
	data, err := c.send(ctx, http.MethodGet, "/repos/"+repo+"/contents/"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode(), "application/vnd.github.raw+json", nil)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return data, true, nil
}

// BranchHead returns the commit a branch of repo points to; found is false when
// the branch does not exist.
func (c *Client) BranchHead(ctx context.Context, repo, branch string) (sha string, found bool, err error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err = c.do(ctx, http.MethodGet, "/repos/"+repo+"/git/ref/heads/"+(&url.URL{Path: branch}).EscapedPath(), nil, &ref)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return "", false, nil
	case err != nil:
		return "", false, err
	case ref.Object.SHA == "":
		return "", false, fmt.Errorf("github: branch %s of %s has no commit", branch, repo)
	}
	return ref.Object.SHA, true, nil
}

// ChangedFile is one file of a comparison between two commits (alias of domain.ChangedFile).
type ChangedFile = domain.ChangedFile

const (
	compareFilesPerPage = 100
	compareMaxPages     = 30 // GitHub lists at most 3000 files of a comparison
)

// Compare lists the files changed between base and head, since their merge
// base (base...head). complete is false when GitHub would not list them all.
func (c *Client) Compare(ctx context.Context, repo, base, head string) (files []ChangedFile, complete bool, err error) {
	for page := 1; page <= compareMaxPages; page++ {
		var resp struct {
			Files []ChangedFile `json:"files"`
		}
		q := url.Values{"per_page": {fmt.Sprint(compareFilesPerPage)}, "page": {fmt.Sprint(page)}}
		path := "/repos/" + repo + "/compare/" + (&url.URL{Path: base + "..." + head}).EscapedPath() + "?" + q.Encode()
		if err := c.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
			return nil, false, fmt.Errorf("github: compare %s...%s: %w", base, head, err)
		}
		files = append(files, resp.Files...)
		if len(resp.Files) < compareFilesPerPage {
			return files, true, nil
		}
	}
	return files, false, nil
}

// ListFiles returns the paths of every file in repo at the commit sha.
// complete is false when GitHub truncated the listing (very large trees).
func (c *Client) ListFiles(ctx context.Context, repo, sha string) (paths []string, complete bool, err error) {
	var resp struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/git/trees/"+url.PathEscape(sha)+"?recursive=1", nil, &resp); err != nil {
		return nil, false, fmt.Errorf("github: list files of %s@%s: %w", repo, sha, err)
	}
	for _, e := range resp.Tree {
		if e.Type == "blob" {
			paths = append(paths, e.Path)
		}
	}
	return paths, !resp.Truncated, nil
}
