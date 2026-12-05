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

// M20, D249: the verify server lists its two tools, relays a call with its
// tool and arguments untouched, and refuses bad arguments before the relay.
func TestVerifyHandler(t *testing.T) {
	var calls []relayed
	srv := httptest.NewServer(VerifyHandler(func(_ context.Context, tool string, args json.RawMessage) (string, error) {
		calls = append(calls, relayed{tool, string(args)})
		if tool == ToolOpenFindings {
			return "", errors.New("the findings could not be listed")
		}
		return `{"evidence_id":"e1"}`, nil
	}))
	t.Cleanup(srv.Close)

	_, init := post(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if !strings.Contains(init, `"name":"verify"`) {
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
	if !slices.Equal(names, VerifyToolNames) {
		t.Errorf("tools = %v, want %v", names, VerifyToolNames)
	}

	_, ok := post(t, srv.URL, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"record_evidence","arguments":{"path":"shot.png","kind":"screenshot","caption":"the cover overlaps the title"}}}`)
	if !strings.Contains(ok, `"isError":false`) || !strings.Contains(ok, "e1") {
		t.Errorf("record_evidence = %s", ok)
	}
	_, bad := post(t, srv.URL, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"open_findings"}}`)
	if !strings.Contains(bad, "could not be listed") || !strings.Contains(bad, `"isError":true`) {
		t.Errorf("a failed call = %s", bad)
	}
	want := []relayed{{ToolRecordEvidence, `{"path":"shot.png","kind":"screenshot","caption":"the cover overlaps the title"}`}, {ToolOpenFindings, `{}`}}
	if !slices.Equal(calls, want) {
		t.Errorf("relayed %+v, want %+v", calls, want)
	}
}

func TestVerifyHandlerRefusesBadArguments_M20(t *testing.T) {
	relayCalls := 0
	srv := httptest.NewServer(VerifyHandler(func(context.Context, string, json.RawMessage) (string, error) { relayCalls++; return "{}", nil }))
	t.Cleanup(srv.Close)
	for _, tc := range []struct{ name, call, want string }{
		{"no path", `{"name":"record_evidence","arguments":{"caption":"c"}}`, "missing path"},
		{"no caption", `{"name":"record_evidence","arguments":{"path":"a.png","caption":" "}}`, "missing caption"},
		{"bad kind", `{"name":"record_evidence","arguments":{"path":"a.png","kind":"video","caption":"c"}}`, "kind must be one of"},
		{"long caption", `{"name":"record_evidence","arguments":{"path":"a.png","caption":"` + strings.Repeat("x", 501) + `"}}`, "at most 500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, body := post(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+tc.call+`}`)
			if !strings.Contains(body, `"isError":true`) || !strings.Contains(body, tc.want) {
				t.Errorf("body = %s, want an error naming %q", body, tc.want)
			}
		})
	}
	if relayCalls != 0 {
		t.Errorf("%d bad calls reached the relay", relayCalls)
	}
}
