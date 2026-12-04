// Package webhooks is the internet-facing receiver for provider webhook
// deliveries (D152, D155). It checks a delivery's signature with the
// connection's secret, drops a replay, and records a hint that something
// changed. The payload is never the new state: the control plane reads the
// state through the paths it already polls, and polling stays the reconciler.
//
// The receiver has no session auth and no API: it can only write hints, and
// only for a delivery signed with a connection's secret.
package webhooks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// MaxBody caps a delivery's body. GitHub caps its own at 25 MiB; the receiver
// reads a handful of fields near the top of a payload and refuses more.
const MaxBody = 1 << 20

// Receiver serves POST /hooks/{connectionID}.
type Receiver struct {
	Store *store.Store
	// Secrets decrypts the connections' webhook secrets.
	Secrets *secrets.Box
	// Decoders check and read a delivery, by provider. A provider with none
	// (Bitbucket) has no endpoint.
	Decoders map[domain.GitProviderKind]connectors.WebhookDecoder
	// TrackerDecoders do the same for tracker connections (Jira, Linear), by
	// kind (M19, D238). A kind with none has no endpoint.
	TrackerDecoders map[tracker.Kind]tracker.Decoder
	Log             *slog.Logger
}

// Handler returns the receiver's routes, including /healthz and /readyz.
func (r *Receiver) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hooks/{connectionID}", r.deliver)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, req *http.Request) {
		if err := r.Store.Pool().Ping(req.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func (r *Receiver) deliver(w http.ResponseWriter, req *http.Request) {
	id, err := uuid.Parse(req.PathValue("connectionID"))
	if err != nil {
		http.NotFound(w, req)
		return
	}
	sec, err := r.Store.GetWebhookSecret(req.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		r.deliverTracker(w, req, id)
		return
	}
	if err != nil {
		r.Log.Error("webhook: read secret", "connection", id, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	decode, ok := r.Decoders[sec.Provider]
	if !ok || len(sec.Encrypted) == 0 {
		// Unknown to the receiver, or no secret yet: answered like an unknown connection.
		http.NotFound(w, req)
		return
	}
	secret, err := r.Secrets.Decrypt(sec.Encrypted)
	if err != nil {
		r.Log.Error("webhook: decrypt secret", "connection", id, "error", err)
		http.Error(w, "secret unreadable", http.StatusInternalServerError)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	delivery, err := decode(secret, req.Header, body)
	switch {
	case errors.Is(err, connectors.ErrBadSignature):
		r.Log.Info("webhook: bad signature, dropped", "connection", id, "provider", sec.Provider)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	case errors.Is(err, connectors.ErrMalformedWebhook):
		http.Error(w, "malformed delivery", http.StatusBadRequest)
		return
	case err != nil:
		r.Log.Error("webhook: decode", "connection", id, "error", err)
		http.Error(w, "decode error", http.StatusInternalServerError)
		return
	}
	if len(delivery.Hints) == 0 {
		w.WriteHeader(http.StatusOK) // a ping, or an event Frankie does not use
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	recorded, err := r.Store.RecordWebhookDelivery(ctx, store.WebhookDelivery{
		ConnectionID: id, Provider: sec.Provider, DeliveryID: delivery.ID, Hints: delivery.Hints})
	if err != nil {
		// 500 makes the provider redeliver, and the delivery was not recorded.
		r.Log.Error("webhook: record", "connection", id, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !recorded {
		r.Log.Info("webhook: replay, dropped", "connection", id, "delivery", delivery.ID)
	} else {
		for _, h := range delivery.Hints {
			r.Log.Info("webhook: recorded", "connection", id, "provider", sec.Provider, "delivery", delivery.ID,
				"repo", h.Repo, "kind", h.Kind, "number", h.Number, "sha", h.SHA)
		}
	}
	// A replay is answered 200 too, so the provider stops retrying it.
	w.WriteHeader(http.StatusOK)
}

// Prune deletes what the replay guard and the hints no longer need, once an
// hour, until ctx ends.
func (r *Receiver) Prune(ctx context.Context) {
	for {
		if err := r.Store.PruneWebhookRecords(ctx, time.Now()); err != nil && ctx.Err() == nil {
			r.Log.Warn("webhook: prune", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// deliverTracker answers a delivery for a connection that is not a git
// connection: a tracker connection's, or nobody's (D238). Checks and answers
// are as for git hosts: 401 for a bad signature, 400 for an unreadable body,
// 200 for a replay.
func (r *Receiver) deliverTracker(w http.ResponseWriter, req *http.Request, id uuid.UUID) {
	sec, err := r.Store.GetTrackerWebhookSecret(req.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, req)
		return
	}
	if err != nil {
		r.Log.Error("webhook: read tracker secret", "connection", id, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	kind := tracker.Kind(sec.Kind)
	decode, ok := r.TrackerDecoders[kind]
	if !ok {
		http.NotFound(w, req)
		return
	}
	secret, found, err := r.trackerSecret(req.Context(), sec)
	if err != nil {
		r.Log.Error("webhook: tracker secret", "connection", id, "error", err)
		http.Error(w, "secret unreadable", http.StatusInternalServerError)
		return
	}
	if !found {
		// No secret yet: answered like an unknown connection.
		http.NotFound(w, req)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	delivery, err := decode(secret, req.Header, body)
	switch {
	case errors.Is(err, connectors.ErrBadSignature):
		r.Log.Info("webhook: bad signature, dropped", "connection", id, "tracker", kind)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	case errors.Is(err, connectors.ErrMalformedWebhook):
		http.Error(w, "malformed delivery", http.StatusBadRequest)
		return
	case err != nil:
		r.Log.Error("webhook: decode", "connection", id, "error", err)
		http.Error(w, "decode error", http.StatusInternalServerError)
		return
	}
	if len(delivery.Scopes) == 0 {
		w.WriteHeader(http.StatusOK) // a ping, or an event Frankie does not use
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	recorded, err := r.Store.RecordTrackerWebhookDelivery(ctx, store.TrackerWebhookDelivery{
		ConnectionID: id, Kind: sec.Kind, DeliveryID: delivery.ID, Scopes: delivery.Scopes})
	if err != nil {
		r.Log.Error("webhook: record", "connection", id, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !recorded {
		r.Log.Info("webhook: replay, dropped", "connection", id, "delivery", delivery.ID)
	} else {
		r.Log.Info("webhook: recorded", "connection", id, "tracker", kind, "delivery", delivery.ID, "scopes", delivery.Scopes)
	}
	w.WriteHeader(http.StatusOK)
}

// trackerSecret returns the secret a tracker connection's deliveries are
// signed with: the connection's own, except that Atlassian signs the webhooks
// of an OAuth app with the app's client secret (D238). found is false when
// there is none yet.
func (r *Receiver) trackerSecret(ctx context.Context, sec store.TrackerWebhookSecret) (secret []byte, found bool, err error) {
	sealed := sec.Encrypted
	if tracker.Kind(sec.Kind) == tracker.KindJira && sec.AuthType == "oauth" {
		app, err := r.Store.GetTrackerOAuthApp(ctx, sec.Kind)
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		sealed = app.SealedClientSecret
	}
	if len(sealed) == 0 {
		return nil, false, nil
	}
	secret, err = r.Secrets.Decrypt(sealed)
	return secret, err == nil, err
}
