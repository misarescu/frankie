package askhuman

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type relayed struct {
	tool string
	args string
}

// M17, D211: the factory-driver server lists the four tools, and a call goes to
// the relay with its tool and arguments untouched.
func TestFactoryDriverHandler(t *testing.T) {
	var calls []relayed
	srv := httptest.NewServer(FactoryDriverHandler(func(_ context.Context, tool string, args json.RawMessage) (string, error) {
		calls = append(calls, relayed{tool, string(args)})
		if tool == ToolFlagRolloutStatus {
			return "", errors.New(`this project has no flag "x"`)
		}
		return `{"ok":true}`, nil
	}))
	t.Cleanup(srv.Close)

	_, init := post(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if !strings.Contains(init, `"name":"factory-driver"`) {
		t.Errorf("initialize = %s", init)
	}
	_, list := post(t, srv.URL, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var out struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(list), &out); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range out.Result.Tools {
		names = append(names, tl.Name)
	}
	if !slices.Equal(names, FactoryDriverToolNames) {
		t.Errorf("tools = %v, want %v", names, FactoryDriverToolNames)
	}

	_, ok := post(t, srv.URL, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"stage_status","arguments":{"stage":"staging"}}}`)
	if !strings.Contains(ok, `"isError":false`) || !strings.Contains(ok, "ok") {
		t.Errorf("stage_status = %s", ok)
	}
	_, bad := post(t, srv.URL, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"flag_rollout_status","arguments":{"flag":"x"}}}`)
	if !strings.Contains(bad, "no flag") || !strings.Contains(bad, `"isError":true`) {
		t.Errorf("a failed call = %s", bad)
	}
	_, status := post(t, srv.URL, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"release_status"}}`)
	if !strings.Contains(status, `"isError":false`) {
		t.Errorf("release_status = %s", status)
	}
	want := []relayed{{ToolStageStatus, `{"stage":"staging"}`}, {ToolFlagRolloutStatus, `{"flag":"x"}`}, {ToolReleaseStatus, `{}`}}
	if !slices.Equal(calls, want) {
		t.Errorf("relayed %+v, want %+v", calls, want)
	}
}

func TestFactoryDriverRefusesBadArguments(t *testing.T) {
	relayCalls := 0
	srv := httptest.NewServer(FactoryDriverHandler(func(context.Context, string, json.RawMessage) (string, error) { relayCalls++; return "{}", nil }))
	t.Cleanup(srv.Close)
	tests := []struct {
		name, call, want string
	}{
		{"no stage", `{"name":"stage_status","arguments":{"stage":" "}}`, "missing stage"},
		{"no flag", `{"name":"flag_rollout_status","arguments":{}}`, "missing flag"},
		{"no reason", `{"name":"propose_rollout_step","arguments":{"flag":"f","step":"internal","decision":"advance"}}`, "missing reason"},
		{"bad decision", `{"name":"propose_rollout_step","arguments":{"flag":"f","step":"internal","decision":"approve","reason":"r"}}`, "advance or hold"},
		{"not an object", `{"name":"propose_rollout_step","arguments":"x"}`, "not a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := post(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+tt.call+`}`)
			if !strings.Contains(got, tt.want) || !strings.Contains(got, `"isError":true`) {
				t.Errorf("reply = %s, want an error naming %q", got, tt.want)
			}
		})
	}
	if relayCalls != 0 {
		t.Errorf("%d refused calls left the sandbox", relayCalls)
	}
}
