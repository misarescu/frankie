package linear

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/tracker"
)

// webhookTolerance is how far a delivery's own timestamp may be from the
// receiver's clock; Linear recommends a minute against replays.
const webhookTolerance = time.Minute

// Decoder verifies a Linear webhook delivery: Linear-Signature is the hex
// HMAC-SHA256 of the raw body under the webhook's secret, Linear-Delivery
// the delivery ID. A signed delivery whose webhookTimestamp is more than a
// minute from now is refused as a replay (connectors.ErrBadSignature); the
// receiver also drops repeated IDs, and a refused delivery costs nothing, as
// a delivery is only a hint and the polls catch up (D152).
//
// Scopes is the team key: data.team.key, else the prefix of data.identifier
// ("FL-12"). A payload that names only data.teamId (an IssueLabel event)
// yields a delivery with no scope: the decoder cannot look the id up, and the
// registered resource types are Issue only, whose payloads carry the team.
func (c Connector) Decoder() tracker.Decoder {
	now := time.Now
	return func(secret []byte, header http.Header, body []byte) (tracker.Delivery, error) {
		return decode(now(), secret, header, body)
	}
}

func decode(now time.Time, secret []byte, header http.Header, body []byte) (tracker.Delivery, error) {
	got, err := hex.DecodeString(strings.TrimSpace(header.Get("Linear-Signature")))
	if err != nil || len(got) == 0 {
		return tracker.Delivery{}, fmt.Errorf("linear webhook: unreadable signature: %w", connectors.ErrBadSignature)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return tracker.Delivery{}, connectors.ErrBadSignature
	}
	id := strings.TrimSpace(header.Get("Linear-Delivery"))
	if id == "" {
		return tracker.Delivery{}, fmt.Errorf("linear webhook: no Linear-Delivery header: %w", connectors.ErrMalformedWebhook)
	}
	var p struct {
		WebhookTimestamp int64 `json:"webhookTimestamp"`
		Data             struct {
			Identifier string `json:"identifier"`
			Team       *struct {
				Key string `json:"key"`
			} `json:"team"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return tracker.Delivery{}, fmt.Errorf("linear webhook: %w: %w", connectors.ErrMalformedWebhook, err)
	}
	if p.WebhookTimestamp != 0 {
		skew := now.Sub(time.UnixMilli(p.WebhookTimestamp))
		if skew < 0 {
			skew = -skew
		}
		if skew > webhookTolerance {
			return tracker.Delivery{}, fmt.Errorf("linear webhook: timestamp %s from now: %w", skew.Round(time.Second), connectors.ErrBadSignature)
		}
	}
	d := tracker.Delivery{ID: id}
	switch {
	case p.Data.Team != nil && p.Data.Team.Key != "":
		d.Scopes = []string{p.Data.Team.Key}
	case strings.Contains(p.Data.Identifier, "-"):
		d.Scopes = []string{p.Data.Identifier[:strings.LastIndex(p.Data.Identifier, "-")]}
	}
	return d, nil
}

// Registrar registers webhooks with conn's credentials.
func (c Connector) Registrar(conn tracker.Connection) tracker.Registrar {
	cl, err := c.client(conn)
	return registrar{c: cl, err: err, oauth: conn.Auth == "oauth"}
}

type registrar struct {
	c     *client
	err   error // from building the client
	oauth bool
}

// webhookResourceTypes are the events Frankie listens to: an issue's changes
// (its text, labels, state, relations and sub-issues all arrive as Issue
// updates). Comments and labels are not read by intake.
var webhookResourceTypes = []string{"Issue"}

// EnsureWebhook makes the team's webhook deliver to url, signed with secret:
// it updates the team's webhook that already has that URL, else creates one.
// Linear webhooks do not expire, so the expiry is zero. Creating or reading
// webhooks needs a workspace administrator's key; an OAuth app token cannot
// hold the admin scope with actor=app (D235).
func (r registrar) EnsureWebhook(ctx context.Context, scope, hookURL, secret string) (time.Time, error) {
	if r.err != nil {
		return time.Time{}, r.err
	}
	err := r.ensure(ctx, scope, hookURL, secret)
	if err != nil && r.oauth {
		err = fmt.Errorf("%w (creating webhooks needs an administrator's personal API key; an OAuth app token cannot hold the admin scope)", err)
	}
	return time.Time{}, err
}

func (r registrar) ensure(ctx context.Context, scope, hookURL, secret string) error {
	tm, err := lookupTeam(ctx, r.c, scope)
	if err != nil {
		return err
	}
	var list struct {
		Webhooks struct {
			Nodes []struct {
				ID   string `json:"id"`
				URL  string `json:"url"`
				Team *struct {
					ID string `json:"id"`
				} `json:"team"`
			} `json:"nodes"`
		} `json:"webhooks"`
	}
	if err := r.c.do(ctx, `query { webhooks(first: 100) { nodes { id url team { id } } } }`, nil, &list); err != nil {
		return err
	}
	for _, w := range list.Webhooks.Nodes {
		if w.Team == nil || w.Team.ID != tm.ID || !connectors.SameHookURL(w.URL, hookURL) {
			continue
		}
		const update = `mutation($id: String!, $input: WebhookUpdateInput!) { webhookUpdate(id: $id, input: $input) { success } }`
		var data struct {
			WebhookUpdate struct{ Success bool } `json:"webhookUpdate"`
		}
		input := map[string]any{"url": hookURL, "secret": secret, "resourceTypes": webhookResourceTypes, "enabled": true}
		if err := r.c.do(ctx, update, map[string]any{"id": w.ID, "input": input}, &data); err != nil {
			return err
		}
		if !data.WebhookUpdate.Success {
			return errors.New("linear: webhookUpdate was not successful")
		}
		return nil
	}
	const create = `mutation($input: WebhookCreateInput!) { webhookCreate(input: $input) { success } }`
	var data struct {
		WebhookCreate struct{ Success bool } `json:"webhookCreate"`
	}
	input := map[string]any{"teamId": tm.ID, "url": hookURL, "secret": secret, "resourceTypes": webhookResourceTypes, "label": "Frankie"}
	if err := r.c.do(ctx, create, map[string]any{"input": input}, &data); err != nil {
		return err
	}
	if !data.WebhookCreate.Success {
		return errors.New("linear: webhookCreate was not successful")
	}
	return nil
}
