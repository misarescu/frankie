package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// OwnedPrefix starts the model_info id of every model Frankie registers. Models
// the gateway has under other ids (a config file's model_list, a person's
// own) are never touched.
const OwnedPrefix = "frankie-"

// ModelSpec is a model Frankie wants the gateway to serve (D166).
type ModelSpec struct {
	Name   string // the model name callers use, e.g. "claude-sonnet-5-5" or "openai/gpt-5.6-terra"
	Model  string // LiteLLM's "<provider>/<id>", e.g. "openrouter/openai/gpt-5.6-terra"
	APIKey string
	// APIBase is the provider's base URL; empty means the provider's own.
	APIBase string
	// Prices are for models LiteLLM's own table lacks: without a price a
	// model's spend is zero and budgets never apply to it (D53).
	InputUSDPerMTok, OutputUSDPerMTok *float64
	RPM, TPM                          *int
	// ReasoningEffort is the deployment's reasoning level ("low", "medium",
	// "high", ...); empty leaves the model's own default (D170).
	ReasoningEffort string
	// Headers are sent to the provider with every call, e.g. Anthropic's beta
	// header for a 1M context window (D170).
	Headers map[string]string
}

// SyncResult is what a sync changed.
type SyncResult struct {
	Added, Removed []string // model_info ids
}

// ModelID is the model_info id for spec. It is a keyed hash of everything that
// decides how the gateway serves the model, the API key included, so a changed
// key or price is a new id: the sync adds that one before removing the old
// one, and an unchanged model keeps its id. The key is the gateway's master
// key, so the id reveals nothing about the API key to a reader of its database.
func (c *Client) ModelID(spec ModelSpec) string {
	canon, _ := json.Marshal(struct {
		Name, Model, APIKey, APIBase string
		In, Out                      *float64
		RPM, TPM                     *int
		Effort                       string
		Headers                      map[string]string
	}{spec.Name, spec.Model, spec.APIKey, spec.APIBase, spec.InputUSDPerMTok, spec.OutputUSDPerMTok, spec.RPM, spec.TPM, spec.ReasoningEffort, spec.Headers})
	mac := hmac.New(sha256.New, []byte(c.masterKey))
	mac.Write(canon)
	return OwnedPrefix + hex.EncodeToString(mac.Sum(nil)[:12])
}

// SyncModels makes the models Frankie owns in the gateway's database equal
// want. It adds what is missing, then removes what is no longer wanted, so a
// model whose key or price changed is never unserved in between. Running it
// again changes nothing.
func (c *Client) SyncModels(ctx context.Context, want []ModelSpec) (SyncResult, error) {
	have, err := c.ownedModelIDs(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	var res SyncResult
	keep := map[string]bool{}
	var errs []error
	for _, spec := range want {
		id := c.ModelID(spec)
		keep[id] = true
		if slices.Contains(have, id) {
			continue
		}
		if err := c.addModel(ctx, id, spec); err != nil {
			errs = append(errs, fmt.Errorf("add model %s: %w", spec.Name, err))
			continue
		}
		res.Added = append(res.Added, id)
	}
	for _, id := range have {
		if keep[id] {
			continue
		}
		if err := c.deleteModel(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("remove model %s: %w", id, err))
			continue
		}
		res.Removed = append(res.Removed, id)
	}
	return res, errors.Join(errs...)
}

// CostMap is LiteLLM's cost map: the prices and capabilities of the models it
// knows, as one JSON object of model name to entry. It is the table the
// gateway bills spend with when a model carries no price of its own, so a
// price read from it matches what a budget is charged (D170). About 3 MB.
func (c *Client) CostMap(ctx context.Context) ([]byte, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/public/litellm_model_cost_map", &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ownedModelIDs lists the ids of the models Frankie registered.
func (c *Client) ownedModelIDs(ctx context.Context) ([]string, error) {
	var out struct {
		Data []struct {
			ModelInfo struct {
				ID string `json:"id"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if err := c.get(ctx, "/model/info", &out); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range out.Data {
		if strings.HasPrefix(m.ModelInfo.ID, OwnedPrefix) {
			ids = append(ids, m.ModelInfo.ID)
		}
	}
	return ids, nil
}

func (c *Client) addModel(ctx context.Context, id string, spec ModelSpec) error {
	params := map[string]any{"model": spec.Model, "api_key": spec.APIKey}
	if spec.APIBase != "" {
		params["api_base"] = spec.APIBase
	}
	if spec.InputUSDPerMTok != nil {
		params["input_cost_per_token"] = *spec.InputUSDPerMTok / 1e6
	}
	if spec.OutputUSDPerMTok != nil {
		params["output_cost_per_token"] = *spec.OutputUSDPerMTok / 1e6
	}
	if spec.ReasoningEffort != "" {
		params["reasoning_effort"] = spec.ReasoningEffort
	}
	if len(spec.Headers) > 0 {
		params["extra_headers"] = spec.Headers
	}
	if spec.RPM != nil {
		params["rpm"] = *spec.RPM
	}
	if spec.TPM != nil {
		params["tpm"] = *spec.TPM
	}
	return c.post(ctx, "/model/new", map[string]any{
		"model_name":     spec.Name,
		"litellm_params": params,
		"model_info":     map[string]any{"id": id},
	}, nil)
}

// deleteModel removes a model by its id. The gateway answers 400 "not found in
// db" for one it does not have, which is the state asked for.
func (c *Client) deleteModel(ctx context.Context, id string) error {
	err := c.post(ctx, "/model/delete", map[string]any{"id": id}, nil)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest && strings.Contains(se.Body, "not found") {
		return nil
	}
	return err
}
