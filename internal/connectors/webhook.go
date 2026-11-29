package connectors

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

// Webhook errors. A decoder returns one of them (wrapped is fine) so the
// receiver can answer without knowing the provider.
var (
	// ErrBadSignature: the delivery was not signed with the connection's secret.
	ErrBadSignature = errors.New("connectors: webhook signature does not match")
	// ErrMalformedWebhook: the delivery is signed but lacks its ID or has an unreadable body.
	ErrMalformedWebhook = errors.New("connectors: malformed webhook delivery")
)

// WebhookDelivery is what a verified delivery says changed (D152). Only the
// repository, the object's number and a commit are read from the payload;
// nothing else is trusted, and none of it is the new state.
type WebhookDelivery struct {
	// ID is the provider's delivery ID, used to drop a replay.
	ID string
	// Hints are what changed; empty for an event Frankie does not use, such as a ping.
	Hints []domain.ProviderHint
}

// WebhookDecoder checks a delivery's signature against secret and reads what
// it reports. Each provider connector has one (GitHub and GitLab; Bitbucket
// stays deferred).
type WebhookDecoder func(secret []byte, header http.Header, body []byte) (WebhookDelivery, error)

// HookSpec is the webhook Frankie wants on a repository.
type HookSpec struct {
	// URL is where the provider delivers, the receiver's public URL for the connection.
	URL string
	// Secret signs the deliveries (GitHub) or is sent as the token (GitLab).
	Secret string
}

// HookResult is what registering a repository's webhook did.
type HookResult struct {
	// ID is the provider's ID of the hook.
	ID string
	// Created is true when the hook did not exist and false when an existing
	// hook with the same URL was updated.
	Created bool
}

// WebhookRegistrar is implemented by a provider client that can create its
// repositories' webhooks (GitHub and GitLab; a GitHub App's webhook belongs
// to the App, so its client refuses).
type WebhookRegistrar interface {
	// EnsureWebhook creates the hook, or updates the one that already
	// delivers to spec.URL, so the call is idempotent.
	EnsureWebhook(ctx context.Context, repo string, spec HookSpec) (HookResult, error)
}

// SameHookURL compares two hook URLs without caring for a trailing slash or
// the case of the host.
func SameHookURL(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return strings.EqualFold(ua.Host, ub.Host) && ua.Scheme == ub.Scheme && strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}
