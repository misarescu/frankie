package gitlab

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
)

// DecodeWebhook checks a GitLab delivery's X-Gitlab-Token against the secret
// (a constant-time compare) and reads what it reports: Issue Hook, Merge
// Request Hook, Pipeline Hook and Job Hook. Other events report nothing.
func DecodeWebhook(secret []byte, h http.Header, body []byte) (connectors.WebhookDelivery, error) {
	if len(secret) == 0 || !tokenEqual(secret, []byte(h.Get("X-Gitlab-Token"))) {
		return connectors.WebhookDelivery{}, connectors.ErrBadSignature
	}
	id := h.Get("X-Gitlab-Event-UUID")
	if id == "" {
		id = h.Get("Idempotency-Key")
	}
	if id == "" {
		// Older GitLab sends neither; an identical body is the same delivery.
		sum := sha256.Sum256(body)
		id = "body-" + hex.EncodeToString(sum[:])
	}
	d := connectors.WebhookDelivery{ID: id}
	event := h.Get("X-Gitlab-Event")
	switch event {
	case "Issue Hook", "Confidential Issue Hook", "Merge Request Hook", "Pipeline Hook", "Job Hook":
	default:
		return d, nil
	}
	var p struct {
		Project struct {
			PathWithNamespace string `json:"path_with_namespace"`
		} `json:"project"`
		Repository struct {
			Homepage string `json:"homepage"`
		} `json:"repository"`
		SHA              string `json:"sha"` // Job Hook
		ObjectAttributes struct {
			IID        int    `json:"iid"`
			SHA        string `json:"sha"` // Pipeline Hook
			LastCommit struct {
				ID string `json:"id"`
			} `json:"last_commit"`
		} `json:"object_attributes"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return connectors.WebhookDelivery{}, fmt.Errorf("%w: %w", connectors.ErrMalformedWebhook, err)
	}
	repo := p.Project.PathWithNamespace
	if repo == "" {
		if u, err := url.Parse(p.Repository.Homepage); err == nil {
			repo = strings.Trim(u.Path, "/")
		}
	}
	if repo == "" {
		return connectors.WebhookDelivery{}, fmt.Errorf("%w: %s without a project", connectors.ErrMalformedWebhook, event)
	}
	hint := domain.ProviderHint{Repo: repo}
	switch event {
	case "Issue Hook", "Confidential Issue Hook":
		hint.Kind, hint.Number = domain.HintIssue, p.ObjectAttributes.IID
	case "Merge Request Hook":
		hint.Kind, hint.Number, hint.SHA = domain.HintChangeRequest, p.ObjectAttributes.IID, p.ObjectAttributes.LastCommit.ID
	case "Pipeline Hook":
		hint.Kind, hint.SHA = domain.HintCI, p.ObjectAttributes.SHA
	case "Job Hook":
		hint.Kind, hint.SHA = domain.HintCI, p.SHA
	}
	d.Hints = []domain.ProviderHint{hint}
	return d, nil
}

// tokenEqual compares in constant time, whatever the lengths.
func tokenEqual(a, b []byte) bool {
	ha, hb := sha256.Sum256(a), sha256.Sum256(b)
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// EnsureWebhook creates the project's webhook, or updates the one that
// already delivers to spec.URL.
func (c *Client) EnsureWebhook(ctx context.Context, repo string, spec connectors.HookSpec) (connectors.HookResult, error) {
	base := projectPath(repo) + "/hooks"
	type hook struct {
		ID  int64  `json:"id"`
		URL string `json:"url"`
	}
	var existing int64
	for page := 1; page <= 10 && existing == 0; page++ {
		var hooks []hook
		if err := c.do(ctx, http.MethodGet, base+"?per_page=100&page="+strconv.Itoa(page), nil, &hooks); err != nil {
			return connectors.HookResult{}, err
		}
		for _, h := range hooks {
			if connectors.SameHookURL(h.URL, spec.URL) {
				existing = h.ID
				break
			}
		}
		if len(hooks) < 100 {
			break
		}
	}
	body := map[string]any{
		"url": spec.URL, "token": spec.Secret,
		"issues_events": true, "confidential_issues_events": true, "merge_requests_events": true,
		"pipeline_events": true, "job_events": true, "push_events": false,
		"enable_ssl_verification": true,
	}
	var out hook
	if existing != 0 {
		if err := c.do(ctx, http.MethodPut, base+"/"+strconv.FormatInt(existing, 10), body, &out); err != nil {
			return connectors.HookResult{}, err
		}
		return connectors.HookResult{ID: strconv.FormatInt(existing, 10)}, nil
	}
	if err := c.do(ctx, http.MethodPost, base, body, &out); err != nil {
		return connectors.HookResult{}, err
	}
	return connectors.HookResult{ID: strconv.FormatInt(out.ID, 10), Created: true}, nil
}
