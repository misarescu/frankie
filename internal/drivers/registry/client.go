package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/drivers"
)

// Media types of the manifests the driver copies.
const (
	mtOCIIndex     = "application/vnd.oci.image.index.v1+json"
	mtOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	mtDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mtDockerV2     = "application/vnd.docker.distribution.manifest.v2+json"
	acceptManifest = mtOCIIndex + ", " + mtOCIManifest + ", " + mtDockerList + ", " + mtDockerV2
)

// client speaks the OCI distribution API to the registries of one call,
// logging in with cred on the host it names and anonymously elsewhere.
type client struct {
	http   *http.Client
	cred   drivers.Credential
	tokens map[string]string // host + scopes -> bearer token
	basic  map[string]bool   // hosts that asked for Basic auth
}

func newClient(h *http.Client, cred drivers.Credential) *client {
	if h == nil {
		h = http.DefaultClient
	}
	cred.Endpoint = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(cred.Endpoint, "https://"), "http://"), "/")
	return &client{http: h, cred: cred, tokens: map[string]string{}, basic: map[string]bool{}}
}

// repoRef is a repository on a host.
type repoRef struct{ host, repo string }

func (t repoRef) url(format string, args ...any) string {
	return "https://" + t.host + "/v2/" + t.repo + fmt.Sprintf(format, args...)
}

func (t repoRef) String() string { return t.host + "/" + t.repo }
func (t repoRef) pull() string   { return "repository:" + t.repo + ":pull" }
func (t repoRef) push() string   { return "repository:" + t.repo + ":pull,push" }

func (c *client) hasLogin(host string) bool { return host == c.cred.Endpoint && c.cred.Secret != "" }

func (c *client) setLogin(req *http.Request, host string) {
	if c.hasLogin(host) {
		req.SetBasicAuth(c.cred.Username, c.cred.Secret)
	}
}

// do sends the request build makes, answering a 401 challenge once: a bearer
// challenge fetches a token for scopes, a Basic one sends the login. A body
// that cannot be rebuilt must be preceded by a request that authenticated.
func (c *client) do(ctx context.Context, host string, scopes []string, build func() (*http.Request, error)) (*http.Response, error) {
	key := host + "|" + strings.Join(scopes, " ")
	for attempt := 0; ; attempt++ {
		req, err := build()
		if err != nil {
			return nil, err
		}
		switch {
		case c.tokens[key] != "":
			req.Header.Set("Authorization", "Bearer "+c.tokens[key])
		case c.basic[host]:
			c.setLogin(req, host)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("registry %s: %w", host, err)
		}
		if resp.StatusCode != http.StatusUnauthorized || attempt > 0 {
			return resp, nil
		}
		challenge := resp.Header.Get("WWW-Authenticate")
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		delete(c.tokens, key)
		scheme, params := parseChallenge(challenge)
		switch scheme {
		case "bearer":
			tok, err := c.fetchToken(ctx, host, params, scopes)
			if err != nil {
				return nil, err
			}
			c.tokens[key] = tok
		case "basic":
			if !c.hasLogin(host) {
				return nil, fmt.Errorf("%w: registry %s asks for a login and the credential is for %q", drivers.ErrInvalidConfig, host, c.cred.Endpoint)
			}
			c.basic[host] = true
		default:
			return nil, fmt.Errorf("%w: registry %s: unauthorized (%q)", drivers.ErrInvalidConfig, host, challenge)
		}
	}
}

// fetchToken gets a bearer token from the realm a challenge names.
func (c *client) fetchToken(ctx context.Context, host string, params map[string]string, scopes []string) (string, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" {
		return "", fmt.Errorf("%w: registry %s: token realm %q", drivers.ErrInvalidConfig, host, params["realm"])
	}
	q := realm.Query()
	if params["service"] != "" {
		q.Set("service", params["service"])
	}
	if len(scopes) == 0 && params["scope"] != "" {
		scopes = []string{params["scope"]}
	}
	for _, s := range scopes {
		q.Add("scope", s)
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	c.setLogin(req, host)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("registry %s: token: %w", host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp, "token for "+host, false)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", fmt.Errorf("registry %s: token: %w", host, err)
	}
	if body.Token == "" {
		body.Token = body.AccessToken
	}
	if body.Token == "" {
		return "", fmt.Errorf("%w: registry %s: token response has no token", drivers.ErrInvalidConfig, host)
	}
	return body.Token, nil
}

// parseChallenge reads a WWW-Authenticate header: its lower-cased scheme and
// its key="value" parameters.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		k, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		var v string
		if strings.HasPrefix(after, `"`) {
			end := strings.Index(after[1:], `"`)
			if end < 0 {
				break
			}
			v, rest = after[1:1+end], after[end+2:]
		} else {
			v, rest, _ = strings.Cut(after, ",")
		}
		params[strings.ToLower(strings.TrimSpace(k))] = v
		rest = strings.TrimLeft(rest, ", ")
	}
	return strings.ToLower(scheme), params
}

// statusError describes an unexpected response. A refused login (401 or 403
// after authenticating) and, when missingIsConfig, a missing object are the
// stage's configuration and fail for good; a server error or anything else is
// a failure to retry.
func statusError(resp *http.Response, what string, missingIsConfig bool) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	msg := fmt.Sprintf("%s: %s %s", what, resp.Status, strings.TrimSpace(string(b)))
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden,
		resp.StatusCode == http.StatusNotFound && missingIsConfig:
		return fmt.Errorf("%w: %s", drivers.ErrInvalidConfig, msg)
	}
	return errors.New(msg)
}

func digestOf(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// manifest is a manifest as the registry served it: its exact bytes, so
// copying it keeps its digest.
type manifest struct {
	Bytes     []byte
	MediaType string
	Digest    string
}

// getManifest fetches ref (a tag or a digest) of t.
func (c *client) getManifest(ctx context.Context, t repoRef, ref string) (manifest, error) {
	resp, err := c.do(ctx, t.host, []string{t.pull()}, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.url("/manifests/%s", ref), nil)
		if req != nil {
			req.Header.Set("Accept", acceptManifest)
		}
		return req, err
	})
	if err != nil {
		return manifest{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return manifest{}, statusError(resp, fmt.Sprintf("get %s:%s", t, ref), true)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return manifest{}, fmt.Errorf("registry %s: %w", t.host, err)
	}
	mt, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	return manifest{Bytes: b, MediaType: strings.TrimSpace(mt), Digest: digestOf(b)}, nil
}

// headManifest returns the digest ref has in t, or "" when it has none. scope
// is the access the caller's token has: pull for a source, push for a target.
func (c *client) headManifest(ctx context.Context, t repoRef, ref, scope string) (string, error) {
	resp, err := c.do(ctx, t.host, []string{scope}, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, t.url("/manifests/%s", ref), nil)
		if req != nil {
			req.Header.Set("Accept", acceptManifest)
		}
		return req, err
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Header.Get("Docker-Content-Digest"), nil
	case http.StatusNotFound:
		return "", nil
	}
	return "", statusError(resp, fmt.Sprintf("head %s:%s", t, ref), false)
}

// putManifest stores m in t under ref.
func (c *client) putManifest(ctx context.Context, t repoRef, ref string, m manifest) error {
	resp, err := c.do(ctx, t.host, []string{t.push()}, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, t.url("/manifests/%s", ref), strings.NewReader(string(m.Bytes)))
		if req != nil {
			req.Header.Set("Content-Type", m.MediaType)
		}
		return req, err
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return statusError(resp, fmt.Sprintf("put %s:%s", t, ref), false)
	}
	return nil
}

// hasBlob reports whether t has the blob. It authenticates for push, which the
// upload that follows needs.
func (c *client) hasBlob(ctx context.Context, t repoRef, digest string) (bool, error) {
	resp, err := c.do(ctx, t.host, []string{t.push()}, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodHead, t.url("/blobs/%s", digest), nil)
	})
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, statusError(resp, fmt.Sprintf("head blob %s in %s", digest, t), false)
}

// copyBlob puts the blob of src into dst: by a cross-repository mount when they
// share a host, else (or when the mount is refused) by streaming it. hasBlob
// has run on dst first.
func (c *client) copyBlob(ctx context.Context, src, dst repoRef, digest string) error {
	var upload string // the session a refused mount opened
	if src.host == dst.host {
		q := url.Values{"mount": {digest}, "from": {src.repo}}
		resp, err := c.do(ctx, dst.host, []string{dst.push(), src.pull()}, func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, http.MethodPost, dst.url("/blobs/uploads/?%s", q.Encode()), nil)
		})
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusCreated:
			return nil
		case resp.StatusCode == http.StatusAccepted:
			upload = resp.Header.Get("Location")
		case resp.StatusCode >= 500:
			return fmt.Errorf("mount %s into %s: %s", digest, dst, resp.Status)
		}
	}
	if upload == "" {
		resp, err := c.do(ctx, dst.host, []string{dst.push()}, func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, http.MethodPost, dst.url("/blobs/uploads/"), nil)
		})
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusAccepted {
			return statusError(resp, "open upload in "+dst.String(), false)
		}
		upload = resp.Header.Get("Location")
	}
	return c.streamBlob(ctx, src, dst, digest, upload)
}

// streamBlob reads the blob from src and puts it, in one request, to the
// upload session.
func (c *client) streamBlob(ctx context.Context, src, dst repoRef, digest, upload string) error {
	get, err := c.do(ctx, src.host, []string{src.pull()}, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, src.url("/blobs/%s", digest), nil)
	})
	if err != nil {
		return err
	}
	defer func() { _ = get.Body.Close() }()
	if get.StatusCode != http.StatusOK {
		return statusError(get, fmt.Sprintf("get blob %s of %s", digest, src), true)
	}
	base, err := url.Parse(dst.url("/blobs/uploads/"))
	if err != nil {
		return err
	}
	loc, err := base.Parse(upload)
	if err != nil {
		return fmt.Errorf("registry %s: upload location %q: %w", dst.host, upload, err)
	}
	q := loc.Query()
	q.Set("digest", digest)
	loc.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, loc.String(), get.Body)
	if err != nil {
		return err
	}
	req.ContentLength = get.ContentLength
	req.Header.Set("Content-Type", "application/octet-stream")
	if tok := c.tokens[dst.host+"|"+dst.push()]; tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else if c.basic[dst.host] {
		c.setLogin(req, dst.host)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("registry %s: %w", dst.host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return statusError(resp, fmt.Sprintf("put blob %s into %s", digest, dst), false)
	}
	return nil
}
