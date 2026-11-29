package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

// hookEvents are the events Frankie asks GitHub to deliver (D152).
var hookEvents = []string{"issues", "pull_request", "check_run", "check_suite", "status", "workflow_run"}

// DecodeWebhook checks a GitHub delivery's X-Hub-Signature-256 (HMAC-SHA256 of
// the raw body) and reads what it reports. issue_comment and every event not
// listed in hookEvents report nothing; ping reports nothing.
func DecodeWebhook(secret []byte, h http.Header, body []byte) (connectors.WebhookDelivery, error) {
	if !validSignature(secret, h.Get("X-Hub-Signature-256"), body) {
		return connectors.WebhookDelivery{}, connectors.ErrBadSignature
	}
	id := h.Get("X-GitHub-Delivery")
	if id == "" {
		return connectors.WebhookDelivery{}, fmt.Errorf("%w: no X-GitHub-Delivery", connectors.ErrMalformedWebhook)
	}
	event := h.Get("X-GitHub-Event")
	d := connectors.WebhookDelivery{ID: id}
	var p struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		SHA   string `json:"sha"` // status
		Issue struct {
			Number int `json:"number"`
		} `json:"issue"`
		PullRequest struct {
			Number int `json:"number"`
			Head   struct {
				SHA string `json:"sha"`
			} `json:"head"`
		} `json:"pull_request"`
		CheckRun struct {
			HeadSHA string `json:"head_sha"`
		} `json:"check_run"`
		CheckSuite struct {
			HeadSHA string `json:"head_sha"`
		} `json:"check_suite"`
		WorkflowRun struct {
			HeadSHA string `json:"head_sha"`
		} `json:"workflow_run"`
	}
	switch event {
	case "issues", "pull_request", "check_run", "check_suite", "status", "workflow_run":
	default:
		return d, nil
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return connectors.WebhookDelivery{}, fmt.Errorf("%w: %w", connectors.ErrMalformedWebhook, err)
	}
	if p.Repository.FullName == "" {
		return connectors.WebhookDelivery{}, fmt.Errorf("%w: %s without a repository", connectors.ErrMalformedWebhook, event)
	}
	hint := domain.ProviderHint{Repo: p.Repository.FullName}
	switch event {
	case "issues":
		hint.Kind, hint.Number = domain.HintIssue, p.Issue.Number
	case "pull_request":
		hint.Kind, hint.Number, hint.SHA = domain.HintChangeRequest, p.PullRequest.Number, p.PullRequest.Head.SHA
	case "check_run":
		hint.Kind, hint.SHA = domain.HintCI, p.CheckRun.HeadSHA
	case "check_suite":
		hint.Kind, hint.SHA = domain.HintCI, p.CheckSuite.HeadSHA
	case "status":
		hint.Kind, hint.SHA = domain.HintCI, p.SHA
	case "workflow_run":
		hint.Kind, hint.SHA = domain.HintCI, p.WorkflowRun.HeadSHA
	}
	d.Hints = []domain.ProviderHint{hint}
	return d, nil
}

func validSignature(secret []byte, header string, body []byte) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(secret) == 0 {
		return false
	}
	want, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// EnsureWebhook creates the repository's webhook, or updates the one that
// already delivers to spec.URL. A GitHub App's webhook is the App's own, set
// in the App's settings, so a client acting as an App refuses.
func (c *Client) EnsureWebhook(ctx context.Context, repo string, spec connectors.HookSpec) (connectors.HookResult, error) {
	if c.appSource != nil {
		return connectors.HookResult{}, errors.New("a GitHub App's webhook is set in the App's settings, not per repository")
	}
	base := "/repos/" + strings.Trim(repo, "/") + "/hooks"
	type hook struct {
		ID     int64 `json:"id"`
		Config struct {
			URL string `json:"url"`
		} `json:"config"`
	}
	var existing int64
	for page := 1; page <= 10 && existing == 0; page++ {
		var hooks []hook
		if err := c.do(ctx, http.MethodGet, base+"?per_page=100&page="+strconv.Itoa(page), nil, &hooks); err != nil {
			return connectors.HookResult{}, err
		}
		for _, h := range hooks {
			if connectors.SameHookURL(h.Config.URL, spec.URL) {
				existing = h.ID
				break
			}
		}
		if len(hooks) < 100 {
			break
		}
	}
	body := map[string]any{
		"active": true,
		"events": hookEvents,
		"config": map[string]any{"url": spec.URL, "content_type": "json", "secret": spec.Secret, "insecure_ssl": "0"},
	}
	var out hook
	if existing != 0 {
		if err := c.do(ctx, http.MethodPatch, base+"/"+strconv.FormatInt(existing, 10), body, &out); err != nil {
			return connectors.HookResult{}, err
		}
		return connectors.HookResult{ID: strconv.FormatInt(existing, 10)}, nil
	}
	body["name"] = "web"
	if err := c.do(ctx, http.MethodPost, base, body, &out); err != nil {
		return connectors.HookResult{}, err
	}
	return connectors.HookResult{ID: strconv.FormatInt(out.ID, 10), Created: true}, nil
}
