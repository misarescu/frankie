// Package bitbucket implements the Bitbucket Cloud REST 2.0 connector (M11).
// Bitbucket specifics stay here; the domain never sees them (invariant 7).
package bitbucket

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

	"github.com/misarescu/frankie/internal/domain"
)

// Client is a Bitbucket REST 2.0 client implementing connectors.Provider.
type Client struct {
	webBaseURL string
	apiBaseURL string
	username   string
	token      string
	http       *http.Client
}

// NewClient returns a Bitbucket client. When username is non-empty, HTTP Basic
// auth (app password / Atlassian API token) is used; otherwise Bearer auth
// (workspace/repository access token) is used.
func NewClient(username, token, webBaseURL, apiBaseURL string) *Client {
	web := strings.TrimRight(strings.TrimSpace(webBaseURL), "/")
	if web == "" {
		web = "https://bitbucket.org"
	}
	api := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if api == "" {
		if strings.EqualFold(web, "https://bitbucket.org") {
			api = "https://api.bitbucket.org/2.0"
		} else {
			api = web + "/rest/api/2.0"
		}
	}
	return &Client{
		webBaseURL: web,
		apiBaseURL: api,
		username:   strings.TrimSpace(username),
		token:      token,
		http:       &http.Client{Timeout: 30 * time.Second},
	}
}

// StatusError is a non-2xx Bitbucket API response.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string   { return fmt.Sprintf("bitbucket: status %d: %s", e.Code, e.Body) }
func (e *StatusError) StatusCode() int { return e.Code }

// ProviderKind returns domain.GitProviderBitbucket.
func (c *Client) ProviderKind() domain.GitProviderKind { return domain.GitProviderBitbucket }

// CommitURL returns the Bitbucket web URL for a commit.
func (c *Client) CommitURL(repo, sha string) string {
	return c.webBaseURL + "/" + strings.TrimPrefix(repo, "/") + "/commits/" + sha
}

// Authorizer authenticates git-over-HTTPS traffic to Bitbucket.
func (c *Client) Authorizer(_ context.Context) (func(*http.Request), error) {
	if c.token == "" {
		return nil, nil
	}
	user := gitUsername(c.username)
	tok := c.token
	return func(r *http.Request) {
		r.SetBasicAuth(user, tok)
	}, nil
}

func (c *Client) setAuth(req *http.Request) {
	if c.token == "" {
		return
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.token)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// TestConnection verifies credentials against Bitbucket.
func (c *Client) TestConnection(ctx context.Context) (string, error) {
	var user struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
	}
	err := c.do(ctx, http.MethodGet, "/user", nil, &user)
	if err == nil {
		name := user.Username
		if name == "" {
			name = user.DisplayName
		}
		if name == "" {
			return "Authenticated to Bitbucket", nil
		}
		return "Authenticated as " + name, nil
	}
	// Repository/workspace access tokens may not have /user scope; fall back to repositories listing.
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusForbidden {
		var page struct {
			Size int `json:"size"`
		}
		if err2 := c.do(ctx, http.MethodGet, "/repositories?role=member&pagelen=1", nil, &page); err2 == nil {
			return fmt.Sprintf("Authenticated to Bitbucket (%d accessible repositories)", page.Size), nil
		}
	}
	return "", err
}

// ListRepositories returns Bitbucket repositories accessible to this connection.
func (c *Client) ListRepositories(ctx context.Context) ([]domain.RemoteRepository, error) {
	type rawRepo struct {
		FullName    string `json:"full_name"`
		Description string `json:"description"`
		IsPrivate   bool   `json:"is_private"`
		MainBranch  *struct {
			Name string `json:"name"`
		} `json:"mainbranch"`
		Links struct {
			Clone []struct {
				Name string `json:"name"`
				Href string `json:"href"`
			} `json:"clone"`
		} `json:"links"`
	}
	var out []domain.RemoteRepository
	nextPath := "/repositories?role=member&pagelen=100"
	for page := 0; page < 5 && nextPath != ""; page++ {
		var resp struct {
			Values []rawRepo `json:"values"`
			Next   string    `json:"next"`
		}
		if err := c.doURL(ctx, http.MethodGet, nextPath, nil, &resp); err != nil {
			return nil, err
		}
		for _, r := range resp.Values {
			if r.FullName == "" {
				continue
			}
			branch := "main"
			if r.MainBranch != nil && r.MainBranch.Name != "" {
				branch = r.MainBranch.Name
			}
			cloneURL := domain.DefaultCloneURL(c.webBaseURL, r.FullName)
			for _, cl := range r.Links.Clone {
				if cl.Name == "https" && cl.Href != "" {
					// Strip any embedded username from Bitbucket's https clone href.
					if u, err := url.Parse(cl.Href); err == nil {
						u.User = nil
						cloneURL = u.String()
					}
					break
				}
			}
			out = append(out, domain.RemoteRepository{
				FullName:      r.FullName,
				CloneURL:      cloneURL,
				DefaultBranch: branch,
				Private:       r.IsPrivate,
				Description:   r.Description,
			})
		}
		nextPath = resp.Next
	}
	return out, nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	return c.doURL(ctx, method, c.apiBaseURL+path, body, out)
}

func (c *Client) doURL(ctx context.Context, method, rawURL string, body, out any) error {
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		rawURL = c.apiBaseURL + rawURL
	}
	data, err := c.sendURL(ctx, method, rawURL, body)
	if err != nil {
		return err
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("bitbucket: decode %s: %w", rawURL, err)
		}
	}
	return nil
}

func (c *Client) send(ctx context.Context, method, path string, body any) ([]byte, error) {
	return c.sendURL(ctx, method, c.apiBaseURL+path, body)
}

func (c *Client) sendURL(ctx context.Context, method, rawURL string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("bitbucket: encode: %w", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return nil, fmt.Errorf("bitbucket: %w", err)
	}
	c.setAuth(req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bitbucket: %s %s: %w", method, rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return nil, &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	return data, nil
}

// ResolveRef resolves a branch, tag, or SHA to its commit SHA.
func (c *Client) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	var commit struct {
		Hash string `json:"hash"`
	}
	if err := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/commit/"+url.PathEscape(ref), nil, &commit); err != nil {
		return "", err
	}
	if commit.Hash == "" {
		return "", fmt.Errorf("bitbucket: empty SHA for %s@%s", repo, ref)
	}
	return commit.Hash, nil
}

// BranchHead returns the commit SHA of branch; found is false if absent.
func (c *Client) BranchHead(ctx context.Context, repo, branch string) (string, bool, error) {
	var out struct {
		Target struct {
			Hash string `json:"hash"`
		} `json:"target"`
	}
	err := c.do(ctx, http.MethodGet, "/repositories/"+repo+"/refs/branches/"+(&url.URL{Path: branch}).EscapedPath(), nil, &out)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return "", false, nil
	case err != nil:
		return "", false, err
	case out.Target.Hash == "":
		return "", false, fmt.Errorf("bitbucket: branch %s of %s has no commit", branch, repo)
	}
	return out.Target.Hash, true, nil
}

// FileAt returns the raw bytes of path in repo at ref.
func (c *Client) FileAt(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	p := (&url.URL{Path: strings.TrimPrefix(path, "/")}).EscapedPath()
	data, err := c.send(ctx, http.MethodGet, "/repositories/"+repo+"/src/"+url.PathEscape(ref)+"/"+p, nil)
	var se *StatusError
	switch {
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return data, true, nil
}

// Compare lists files changed between base and head (changes on head since merge base).
func (c *Client) Compare(ctx context.Context, repo, base, head string) ([]domain.ChangedFile, bool, error) {
	spec := url.PathEscape(head) + ".." + url.PathEscape(base)
	type diffEntry struct {
		Status string `json:"status"` // added, removed, modified, renamed
		Old    *struct {
			Path string `json:"path"`
		} `json:"old"`
		New *struct {
			Path string `json:"path"`
		} `json:"new"`
	}
	var files []domain.ChangedFile
	next := c.apiBaseURL + "/repositories/" + repo + "/diffstat/" + spec + "?pagelen=100"
	complete := true
	for page := 0; page < 30 && next != ""; page++ {
		var resp struct {
			Values []diffEntry `json:"values"`
			Next   string      `json:"next"`
		}
		if err := c.doURL(ctx, http.MethodGet, next, nil, &resp); err != nil {
			return nil, false, fmt.Errorf("bitbucket: compare %s...%s: %w", base, head, err)
		}
		for _, e := range resp.Values {
			cf := domain.ChangedFile{Status: e.Status}
			if e.New != nil {
				cf.Filename = e.New.Path
			}
			if e.Old != nil {
				if cf.Filename == "" {
					cf.Filename = e.Old.Path
				} else if e.Status == "renamed" {
					cf.PreviousFilename = e.Old.Path
				}
			}
			files = append(files, cf)
		}
		next = resp.Next
		if page == 29 && next != "" {
			complete = false
		}
	}

	// Best-effort unified diff attachment for protected/test-deletion gates.
	if rawDiff, err := c.send(ctx, http.MethodGet, "/repositories/"+repo+"/diff/"+spec, nil); err == nil {
		patches := splitUnifiedDiff(string(rawDiff))
		for i := range files {
			if p, ok := patches[files[i].Filename]; ok {
				files[i].Patch = p
			}
		}
	}
	return files, complete, nil
}

func splitUnifiedDiff(diff string) map[string]string {
	out := make(map[string]string)
	sections := strings.Split(diff, "diff --git ")
	for _, sec := range sections[1:] {
		nl := strings.IndexByte(sec, '\n')
		if nl < 0 {
			continue
		}
		header := sec[:nl]
		body := sec[nl+1:]
		_, bPart, ok := strings.Cut(header, " b/")
		if !ok {
			continue
		}
		out[strings.TrimSpace(bPart)] = body
	}
	return out
}

// ListFiles lists all file paths in repo at commit sha.
func (c *Client) ListFiles(ctx context.Context, repo, sha string) ([]string, bool, error) {
	var paths []string
	next := c.apiBaseURL + "/repositories/" + repo + "/src/" + url.PathEscape(sha) + "/?max_depth=10&pagelen=100"
	complete := true
	for page := 0; page < 50 && next != ""; page++ {
		var resp struct {
			Values []struct {
				Path string `json:"path"`
				Type string `json:"type"`
			} `json:"values"`
			Next string `json:"next"`
		}
		if err := c.doURL(ctx, http.MethodGet, next, nil, &resp); err != nil {
			return nil, false, fmt.Errorf("bitbucket: list files of %s@%s: %w", repo, sha, err)
		}
		for _, v := range resp.Values {
			if v.Type == "commit_file" {
				paths = append(paths, v.Path)
			}
		}
		next = resp.Next
		if page == 49 && next != "" {
			complete = false
		}
	}
	return paths, complete, nil
}

// gitUsername is the user git over HTTPS authenticates as (D239). An access
// token authenticates as x-token-auth. An Atlassian API token signs REST calls
// with the account's email, but git refuses the email and takes the fixed
// user x-bitbucket-api-token-auth; an app password keeps its username.
func gitUsername(username string) string {
	switch {
	case username == "":
		return "x-token-auth"
	case strings.Contains(username, "@"):
		return "x-bitbucket-api-token-auth"
	default:
		return username
	}
}
