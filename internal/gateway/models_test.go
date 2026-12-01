package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// stateGateway answers like LiteLLM's model endpoints with store_model_in_db
// (checked against litellm v1.106.6, see models_smoke_test.go): /model/info
// lists models, /model/new fails with 500 for an id it has, and /model/delete
// fails with 400 "not found in db" for one it lacks.
type stateGateway struct {
	mu     sync.Mutex
	models map[string]map[string]any // by model_info.id: the /model/new body
	calls  []string                  // "POST /model/new <id>"
	// failAdd makes /model/new fail for these model names.
	failAdd map[string]bool
}

func newStateGateway(t *testing.T) (*stateGateway, *Client) {
	t.Helper()
	g := &stateGateway{models: map[string]map[string]any{}, failAdd: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "sk-master")
	if err != nil {
		t.Fatal(err)
	}
	return g, c
}

func (g *stateGateway) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer sk-master" {
		http.Error(w, `{"error":"bad master key"}`, http.StatusUnauthorized)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	idOf := func() string {
		if mi, ok := body["model_info"].(map[string]any); ok {
			s, _ := mi["id"].(string)
			return s
		}
		s, _ := body["id"].(string)
		return s
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /model/info":
		data := []map[string]any{}
		for id, m := range g.models {
			data = append(data, map[string]any{"model_name": m["model_name"], "model_info": map[string]any{"id": id, "db_model": true}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	case "POST /model/new":
		id := idOf()
		g.calls = append(g.calls, "add "+id)
		name, _ := body["model_name"].(string)
		if _, dup := g.models[id]; dup || g.failAdd[name] {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"{'error': 'Failed to add model to db.'}"}}`))
			return
		}
		g.models[id] = body
		_ = json.NewEncoder(w).Encode(map[string]any{"model_id": id})
	case "POST /model/delete":
		id := idOf()
		g.calls = append(g.calls, "delete "+id)
		if _, ok := g.models[id]; !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"{'error': 'Model with id=` + id + ` not found in db'}"}}`))
			return
		}
		delete(g.models, id)
		_, _ = w.Write([]byte(`{"message":"deleted"}`))
	default:
		http.NotFound(w, r)
	}
}

func (g *stateGateway) names() []string {
	var out []string
	for _, m := range g.models {
		out = append(out, m["model_name"].(string))
	}
	slices.Sort(out)
	return out
}

func f64(v float64) *float64 { return &v }
func i(v int) *int           { return &v }

func TestSyncModelsRegistersWhatIsWanted(t *testing.T) { // M14, D166
	g, c := newStateGateway(t)
	want := []ModelSpec{
		{Name: "claude-sonnet-5-5", Model: "anthropic/claude-sonnet-5-5", APIKey: "sk-ant"},
		{Name: "openai/gpt-5.6-terra", Model: "openrouter/openai/gpt-5.6-terra", APIKey: "sk-or", APIBase: "https://openrouter.ai/api/v1",
			InputUSDPerMTok: f64(2), OutputUSDPerMTok: f64(12), RPM: i(60), TPM: i(100000)},
	}
	res, err := c.SyncModels(t.Context(), want)
	if err != nil || len(res.Added) != 2 || len(res.Removed) != 0 {
		t.Fatalf("SyncModels = %+v, %v", res, err)
	}
	if got := g.names(); !slices.Equal(got, []string{"claude-sonnet-5-5", "openai/gpt-5.6-terra"}) {
		t.Fatalf("models = %v", got)
	}
	m := g.models[c.ModelID(want[1])]
	params := m["litellm_params"].(map[string]any)
	if params["model"] != "openrouter/openai/gpt-5.6-terra" || params["api_key"] != "sk-or" || params["api_base"] != "https://openrouter.ai/api/v1" ||
		params["rpm"] != float64(60) || params["tpm"] != float64(100000) ||
		params["input_cost_per_token"] != 2e-6 || params["output_cost_per_token"] != 12e-6 {
		t.Errorf("litellm_params = %v", params)
	}
	plain := g.models[c.ModelID(want[0])]["litellm_params"].(map[string]any)
	for _, k := range []string{"api_base", "rpm", "tpm", "input_cost_per_token", "output_cost_per_token"} {
		if _, set := plain[k]; set {
			t.Errorf("unset %s was sent: %v", k, plain)
		}
	}
	if !strings.HasPrefix(c.ModelID(want[0]), OwnedPrefix) {
		t.Errorf("id %q lacks the prefix %q", c.ModelID(want[0]), OwnedPrefix)
	}
}

// A variant's effort and extra headers are deployment parameters, and part of
// the id so that changing one swaps the model without a gap (D170).
func TestSyncModelsSendsEffortAndHeaders(t *testing.T) { // M14, D170
	g, c := newStateGateway(t)
	spec := ModelSpec{Name: "claude-sonnet-5-5-high-1m", Model: "anthropic/claude-sonnet-5-5", APIKey: "k", ReasoningEffort: "high",
		Headers: map[string]string{"anthropic-beta": "context-1m-2025-08-07"}}
	if _, err := c.SyncModels(t.Context(), []ModelSpec{spec}); err != nil {
		t.Fatal(err)
	}
	params := g.models[c.ModelID(spec)]["litellm_params"].(map[string]any)
	headers, _ := params["extra_headers"].(map[string]any)
	if params["model"] != "anthropic/claude-sonnet-5-5" || params["reasoning_effort"] != "high" || headers["anthropic-beta"] != "context-1m-2025-08-07" {
		t.Errorf("litellm_params = %v", params)
	}
	plain := ModelSpec{Name: "a", Model: "anthropic/a", APIKey: "k"}
	for name, other := range map[string]ModelSpec{
		"effort":  {Name: "a", Model: "anthropic/a", APIKey: "k", ReasoningEffort: "low"},
		"headers": {Name: "a", Model: "anthropic/a", APIKey: "k", Headers: map[string]string{"x": "y"}},
	} {
		if c.ModelID(plain) == c.ModelID(other) {
			t.Errorf("changing the %s keeps the id", name)
		}
	}
	if _, err := c.SyncModels(t.Context(), []ModelSpec{plain}); err != nil {
		t.Fatal(err)
	}
	p := g.models[c.ModelID(plain)]["litellm_params"].(map[string]any)
	for _, k := range []string{"reasoning_effort", "extra_headers"} {
		if _, set := p[k]; set {
			t.Errorf("unset %s was sent: %v", k, p)
		}
	}
}

func TestCostMapReadsTheGatewaysPublicTable(t *testing.T) { // M14, D170
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/public/litellm_model_cost_map" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"claude-sonnet-4-5":{"input_cost_per_token":3e-06}}`))
	}))
	defer srv.Close()
	c, err := New(srv.URL, "sk-master")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.CostMap(t.Context())
	if err != nil || !strings.Contains(string(raw), "claude-sonnet-4-5") {
		t.Errorf("CostMap = %s, %v", raw, err)
	}
}

func TestSyncModelsIsIdempotent(t *testing.T) { // M14, D166
	g, c := newStateGateway(t)
	want := []ModelSpec{{Name: "a", Model: "anthropic/a", APIKey: "k"}, {Name: "b", Model: "openai/b", APIKey: "k"}}
	if _, err := c.SyncModels(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	before := len(g.calls)
	res, err := c.SyncModels(t.Context(), want)
	if err != nil || len(res.Added)+len(res.Removed) != 0 {
		t.Fatalf("second sync = %+v, %v", res, err)
	}
	if len(g.calls) != before {
		t.Errorf("second sync wrote: %v", g.calls[before:])
	}
}

func TestSyncModelsReplacesAChangedModelWithoutAGap(t *testing.T) { // M14, D166
	g, c := newStateGateway(t)
	old := ModelSpec{Name: "a", Model: "anthropic/a", APIKey: "old-key"}
	if _, err := c.SyncModels(t.Context(), []ModelSpec{old}); err != nil {
		t.Fatal(err)
	}
	g.calls = nil
	changed := ModelSpec{Name: "a", Model: "anthropic/a", APIKey: "new-key"}
	res, err := c.SyncModels(t.Context(), []ModelSpec{changed})
	if err != nil || len(res.Added) != 1 || len(res.Removed) != 1 {
		t.Fatalf("SyncModels = %+v, %v", res, err)
	}
	if want := []string{"add " + c.ModelID(changed), "delete " + c.ModelID(old)}; !slices.Equal(g.calls, want) {
		t.Errorf("calls = %v, want add before delete: %v", g.calls, want)
	}
	if got := g.names(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("models = %v", got)
	}
	// Each of the key, price, base URL and limits is part of the id.
	base := ModelSpec{Name: "a", Model: "anthropic/a", APIKey: "k"}
	for name, other := range map[string]ModelSpec{
		"key":    {Name: "a", Model: "anthropic/a", APIKey: "k2"},
		"base":   {Name: "a", Model: "anthropic/a", APIKey: "k", APIBase: "http://x"},
		"price":  {Name: "a", Model: "anthropic/a", APIKey: "k", InputUSDPerMTok: f64(1)},
		"rpm":    {Name: "a", Model: "anthropic/a", APIKey: "k", RPM: i(5)},
		"tpm":    {Name: "a", Model: "anthropic/a", APIKey: "k", TPM: i(5)},
		"output": {Name: "a", Model: "anthropic/a", APIKey: "k", OutputUSDPerMTok: f64(1)},
	} {
		if c.ModelID(base) == c.ModelID(other) {
			t.Errorf("changing the %s keeps the id", name)
		}
	}
	again := ModelSpec{Name: "a", Model: "anthropic/a", APIKey: "k"}
	if c.ModelID(base) != c.ModelID(again) {
		t.Error("the id is not deterministic")
	}
}

func TestSyncModelsRemovesOnlyWhatItOwns(t *testing.T) { // M14, D166
	g, c := newStateGateway(t)
	g.models["from-config-file"] = map[string]any{"model_name": "legacy"}
	gone := ModelSpec{Name: "gone", Model: "openai/gone", APIKey: "k"}
	if _, err := c.SyncModels(t.Context(), []ModelSpec{gone}); err != nil {
		t.Fatal(err)
	}
	res, err := c.SyncModels(t.Context(), nil)
	if err != nil || len(res.Removed) != 1 {
		t.Fatalf("SyncModels(nil) = %+v, %v", res, err)
	}
	if got := g.names(); !slices.Equal(got, []string{"legacy"}) {
		t.Errorf("models = %v, want only the one Frankie does not own", got)
	}
}

func TestSyncModelsKeepsGoingAfterAFailure(t *testing.T) { // M14, D166
	g, c := newStateGateway(t)
	g.failAdd["bad"] = true
	res, err := c.SyncModels(t.Context(), []ModelSpec{
		{Name: "bad", Model: "openai/bad", APIKey: "k"},
		{Name: "good", Model: "openai/good", APIKey: "k"},
	})
	if err == nil || !strings.Contains(err.Error(), "add model bad") {
		t.Fatalf("err = %v, want the failed model named", err)
	}
	if len(res.Added) != 1 || !slices.Equal(g.names(), []string{"good"}) {
		t.Errorf("res = %+v, models = %v; want good added", res, g.names())
	}
	// A retry once the failure is gone converges.
	g.failAdd["bad"] = false
	if _, err := c.SyncModels(t.Context(), []ModelSpec{{Name: "bad", Model: "openai/bad", APIKey: "k"}, {Name: "good", Model: "openai/good", APIKey: "k"}}); err != nil {
		t.Fatal(err)
	}
	if got := g.names(); !slices.Equal(got, []string{"bad", "good"}) {
		t.Errorf("models = %v", got)
	}
}

func TestSyncModelsTreatsAMissingModelAsDeleted(t *testing.T) { // M14, D166
	g, c := newStateGateway(t)
	if err := c.deleteModel(t.Context(), OwnedPrefix+"nope"); err != nil {
		t.Errorf("deleteModel of a missing model = %v, want nil", err)
	}
	g.models[OwnedPrefix+"x"] = map[string]any{"model_name": "x"}
	// The gateway refuses with another 400: that is a real failure.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	bad, _ := New(srv.URL, "sk-master")
	if err := bad.deleteModel(t.Context(), OwnedPrefix+"x"); err == nil {
		t.Error("deleteModel hid an unrelated 400")
	}
}

func TestSyncModelsGatewayDown(t *testing.T) { // M14, D166
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "sk-master")
	if _, err := c.SyncModels(t.Context(), []ModelSpec{{Name: "a", Model: "openai/a", APIKey: "k"}}); err == nil {
		t.Fatal("SyncModels succeeded against a failing gateway")
	}
}
