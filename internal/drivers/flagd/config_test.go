package flagd

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/drivers"
)

const goodConfig = `{"repo":"misarescu/Goodreads-CD","path":"apps/goodreads/staging/flags.json",
 "evaluateURL":"http://flagd.staging.svc:8016/ofrep/v1",
 "rules":{"internal":{"in":[{"var":"email"},["a@example.com"]]},"test-pool":{"==":[{"var":"pool"},"beta"]}}}`

// M13, D160.
func TestParseConfig(t *testing.T) {
	c, err := parseConfig(json.RawMessage(goodConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c.Branch != "main" || c.Rules.Internal == nil || c.Rules.TestPool == nil {
		t.Errorf("config = %+v, want the default branch and both rules", c)
	}
	// Rules are optional.
	c, err = parseConfig(json.RawMessage(`{"repo":"o/r","path":"flags.json","evaluateURL":"https://flagd.example/ofrep/v1/","branch":"stage"}`))
	if err != nil || c.Branch != "stage" || c.Rules.Internal != nil {
		t.Errorf("config without rules = %+v, %v", c, err)
	}
}

func TestParseConfigRejects(t *testing.T) {
	const base = `"repo":"o/r","path":"flags.json","evaluateURL":"http://flagd:8016/ofrep/v1"`
	tests := []struct{ name, config, want string }{
		{"empty", `{}`, "is not owner/name"},
		{"unknown key", `{` + base + `,"image":"x"}`, "unknown field"},
		{"unknown rule", `{` + base + `,"rules":{"admins":{}}}`, "unknown field"},
		{"repo", `{"repo":"nope","path":"flags.json","evaluateURL":"http://x"}`, `repo "nope"`},
		{"branch", `{` + base + `,"branch":"a..b"}`, `branch "a..b"`},
		{"yaml path", `{"repo":"o/r","path":"flags.yaml","evaluateURL":"http://x"}`, "must be a clean relative path to a .json file"},
		{"absolute path", `{"repo":"o/r","path":"/flags.json","evaluateURL":"http://x"}`, "must be a clean relative path"},
		{"escaping path", `{"repo":"o/r","path":"../flags.json","evaluateURL":"http://x"}`, "must be a clean relative path"},
		{"no evaluateURL", `{"repo":"o/r","path":"flags.json"}`, "evaluateURL"},
		{"ftp evaluateURL", `{"repo":"o/r","path":"flags.json","evaluateURL":"ftp://x"}`, "http(s) URL"},
		{"credentials", `{"repo":"o/r","path":"flags.json","evaluateURL":"http://u:p@x"}`, "without credentials"},
		{"query", `{"repo":"o/r","path":"flags.json","evaluateURL":"http://x/?a=1"}`, "query or fragment"},
		{"rule not an object", `{` + base + `,"rules":{"internal":true}}`, "rules.internal must be a JSON object"},
		{"rule null", `{` + base + `,"rules":{"test-pool":null}}`, "rules.test-pool must be a JSON object"},
		{"rule list", `{` + base + `,"rules":{"internal":[1]}}`, "rules.internal must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := New(nil, nil).ValidateConfig(t.Context(), json.RawMessage(tt.config))
			if !errors.Is(err, drivers.ErrInvalidConfig) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ValidateConfig = %v, want ErrInvalidConfig containing %q", err, tt.want)
			}
		})
	}
}

// A step that opens a flag to an audience needs that audience's rule.
func TestValidateSteps(t *testing.T) {
	d := New(nil, nil)
	const base = `"repo":"o/r","path":"flags.json","evaluateURL":"http://flagd:8016/ofrep/v1"`
	internalOnly := json.RawMessage(`{` + base + `,"rules":{"internal":{"==":[1,1]}}}`)
	none := json.RawMessage(`{` + base + `}`)
	all := []drivers.RolloutStep{{Name: "internal"}, {Name: "test-pool"}, {Name: "percentage", Percentage: 25}, {Name: "full"}}

	if err := d.ValidateSteps(json.RawMessage(goodConfig), all); err != nil {
		t.Errorf("full config = %v", err)
	}
	if err := d.ValidateSteps(none, []drivers.RolloutStep{{Name: "percentage", Percentage: 25}, {Name: "full"}}); err != nil {
		t.Errorf("percentage and full need no rule: %v", err)
	}
	err := d.ValidateSteps(internalOnly, all)
	if !errors.Is(err, drivers.ErrInvalidConfig) || !strings.Contains(err.Error(), "step test-pool needs rules.test-pool") || strings.Contains(err.Error(), "needs rules.internal") {
		t.Errorf("without the test pool's rule = %v", err)
	}
	err = d.ValidateSteps(none, all)
	if !errors.Is(err, drivers.ErrInvalidConfig) || !strings.Contains(err.Error(), "needs rules.internal") || !strings.Contains(err.Error(), "needs rules.test-pool") {
		t.Errorf("without rules = %v", err)
	}
	if err := d.ValidateSteps(json.RawMessage(`{}`), all); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("an invalid config = %v", err)
	}
	// Through the wrapper the registry hands out.
	if err := drivers.ValidateSteps(drivers.Checked(d), none, all); !errors.Is(err, drivers.ErrInvalidConfig) {
		t.Errorf("through Checked = %v", err)
	}
}
