package runnertest

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The Responses API (Codex): input items instead of messages, tools that may
// sit in a namespace, function calls instead of tool_calls.
func TestFakeModelResponses(t *testing.T) {
	f := NewFakeModel(t, "exec_command")
	f.ShellArg = "cmd"
	f.AskTool = "mcp__frankie__ask_human"
	post := func(body string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL()+"/v1/responses", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer sk")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tools := `"tools":[{"type":"function","name":"exec_command"},{"type":"namespace","name":"mcp__frankie","tools":[{"type":"function","name":"ask_human"}]}]`
	got := post(`{"model":"m","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]}],` + tools + `}`)
	for _, want := range []string{"event: response.created", `"type":"function_call"`, `"namespace":"mcp__frankie"`, `"name":"ask_human"`, "event: response.completed", `"input_tokens":100`} {
		if !strings.Contains(got, want) {
			t.Errorf("streamed answer lacks %q:\n%s", want, got)
		}
	}
	got = post(`{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]},` +
		`{"type":"function_call_output","call_id":"call_1","output":"ok"}],` + tools + `}`)
	if !strings.Contains(got, FinalPrefix+"go") || strings.Contains(got, `"function_call"`) || !strings.Contains(got, `"output_text"`) {
		t.Errorf("answer after a tool result = %s", got)
	}
	reqs := f.Requests()
	if len(reqs) != 2 || reqs[0].API != "openai" || reqs[0].Auth != "Bearer sk" || !slices.Equal(reqs[0].Tools, []string{"exec_command", "mcp__frankie__ask_human"}) ||
		!reqs[0].SawUser("go") || reqs[0].ToolResult || !reqs[1].ToolResult || !slices.Equal(reqs[1].ToolResults, []string{"ok"}) {
		t.Errorf("requests = %+v", reqs)
	}
}

func TestFakeModelScript(t *testing.T) {
	f := NewFakeModel(t, "bash")
	post := func(path, body string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("x-api-key", "sk")
		if strings.HasPrefix(path, "/v1beta/") {
			req.Header.Del("x-api-key")
			req.Header.Set("x-goog-api-key", "gk")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tests := []struct {
		name, path, body string
		want             []string
	}{
		{"openai, streamed, calls the shell", "/v1/chat/completions",
			`{"model":"m","stream":true,"messages":[{"role":"user","content":"go"}],"tools":[{"function":{"name":"bash"}}]}`,
			[]string{`"name":"bash"`, `"tool_calls"`, FirstAnswer, "[DONE]"}},
		{"openai, after a tool result", "/v1/chat/completions",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"go"}]},{"role":"tool","content":"ok"}],"tools":[{"function":{"name":"bash"}}]}`,
			[]string{FinalPrefix + "go", `"finish_reason":"stop"`}},
		{"anthropic, streamed, calls the shell", "/v1/messages",
			`{"model":"m","stream":true,"messages":[{"role":"user","content":"go"}],"tools":[{"name":"bash"}]}`,
			[]string{"event: message_start", `"type":"tool_use"`, `"stop_reason":"tool_use"`, "event: message_stop"}},
		{"anthropic, steer injected as a system entry", "/v1/messages",
			`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]},{"role":"system","content":[{"type":"text","text":"also bananas"}]}],"tools":[{"name":"bash"}]}`,
			[]string{FinalPrefix + "also bananas", `"stop_reason":"end_turn"`}},
		{"gemini, streamed, calls the shell", "/v1beta/models/fake:streamGenerateContent?alt=sse",
			`{"contents":[{"role":"user","parts":[{"text":"<USER_REQUEST>\ngo\n</USER_REQUEST>\n<ADDITIONAL_METADATA>x</ADDITIONAL_METADATA>"}]}],"tools":[{"functionDeclarations":[{"name":"bash"}]}]}`,
			[]string{"data: ", `"functionCall"`, `"name":"bash"`, FirstAnswer, `"promptTokenCount":100`}},
		{"gemini, after a tool result in a model turn", "/v1beta/models/fake:generateContent",
			`{"contents":[{"role":"user","parts":[{"text":"go"}]},{"role":"model","parts":[{"functionResponse":{"name":"bash","response":{"output":"ok"}}}]},{"role":"user","parts":[{"text":"<USER_REQUEST>\nalso bananas\n</USER_REQUEST>"}]}],"tools":[{"functionDeclarations":[{"name":"bash"}]}]}`,
			[]string{FinalPrefix + "go | also bananas", `"finishReason":"STOP"`, `ok`}},
		{"no tools: no tool call", "/v1/messages",
			`{"model":"m","messages":[{"role":"user","content":"name this"}]}`,
			[]string{FirstAnswer, `"stop_reason":"end_turn"`}},
	}
	for _, tt := range tests {
		got := post(tt.path, tt.body)
		for _, w := range tt.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: answer lacks %q:\n%s", tt.name, w, got)
			}
		}
	}
	reqs := f.Requests()
	if len(reqs) != len(tests) || reqs[0].API != "openai" || reqs[2].API != "anthropic" || reqs[0].Auth != "sk" ||
		!reqs[1].ToolResult || !reqs[3].SawUser("bananas") || len(f.TaskRequests()) != 6 ||
		reqs[4].API != "gemini" || reqs[4].Model != "fake" || reqs[4].Auth != "gk" || !reqs[4].SawUser("go") || reqs[4].SawUser("ADDITIONAL_METADATA") ||
		!reqs[5].ToolResult || !reqs[5].SawUser("bananas") {
		t.Errorf("requests = %+v", reqs)
	}
	if got := post("/v1/embeddings", `{}`); !strings.Contains(got, "404") {
		t.Errorf("unknown path answered %q", got)
	}
}
