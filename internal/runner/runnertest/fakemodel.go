// Package runnertest helps test harness adapters against their real binaries
// without spending model usage: a scripted fake model endpoint speaking both
// gateway APIs, an event recorder, the agent pod's environment and a
// conformance suite every adapter runs.
package runnertest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Script of the fake model.
const (
	// AskQuestion is what the fake model asks with the ask-human tool.
	AskQuestion = "Which port should the server listen on?"
	// FirstAnswer is the text of the first answer, which also calls the shell tool.
	FirstAnswer = "Writing the file."
	// ShellCommand is what that tool call runs.
	ShellCommand = "echo hello > hello.txt"
	// ToolCallID identifies that tool call.
	ToolCallID = "call_1"
	// FinalPrefix starts every answer after a tool result, followed by the
	// user messages the model saw.
	FinalPrefix = "Done. Users: "
)

// FakeModel is a scripted model endpoint serving OpenAI-compatible chat
// completions (/v1/chat/completions), Responses (/v1/responses), Anthropic
// Messages (/v1/messages) and Gemini generateContent
// (/v1beta/models/<model>:generateContent and :streamGenerateContent),
// streamed or not. A request without a tool result in its history gets
// FirstAnswer and a call to the shell tool running ShellCommand; one with a
// tool result gets FinalPrefix followed by the user messages it saw. Every
// answer reports 100 input and 20 output tokens.
type FakeModel struct {
	srv       *httptest.Server
	shellTool string
	// AskTool, when set, is the tool the first answer calls instead of the
	// shell, with AskQuestion as its question (the ask-human tool).
	AskTool string
	// ShellArg is the field of the shell tool's input that holds the command;
	// default "command".
	ShellArg string
	// Command, when set, is what the shell call runs instead of ShellCommand.
	Command string
	// ShellInput, when set, makes the arguments of the shell call from the
	// command, for a harness whose shell tool does not take a single string
	// field; it wins over ShellArg.
	ShellInput func(command string) map[string]any
	// AskInput likewise makes the arguments of the ask-human call.
	AskInput func(question string) map[string]any
	// Hold, when set before the first request, blocks the first scripted
	// answer until it is closed, so a test can act while the agent loop is
	// mid-turn.
	Hold chan struct{}

	mu       sync.Mutex
	requests []Request
	held     bool
}

// Request is what the fake model saw of one request.
type Request struct {
	API   string // "openai", "anthropic" or "gemini"
	Auth  string // Authorization header, else x-api-key, else x-goog-api-key
	Model string
	Tools []string
	// Users are the texts of user messages, and of messages a harness
	// injects on the user's behalf mid-turn; tool results are excluded.
	Users []string
	// ToolResult is whether the history held a tool result.
	ToolResult bool
	// ToolResults are the texts of the tool results in the history.
	ToolResults []string
}

// NewFakeModel serves the fake until the test ends; shellTool is the name of
// the harness's shell tool (Claude Code: Bash, opencode: shell, pi: bash).
func NewFakeModel(t *testing.T, shellTool string) *FakeModel {
	t.Helper()
	f := &FakeModel{shellTool: shellTool}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// URL is the base URL, as the LLM gateway's (without /v1).
func (f *FakeModel) URL() string { return f.srv.URL }

// Requests returns the requests seen so far.
func (f *FakeModel) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// TaskRequests are the requests that carried the agent's tools, leaving out
// a harness's own side requests (titles, summaries).
func (f *FakeModel) TaskRequests() []Request {
	var out []Request
	for _, r := range f.Requests() {
		if len(r.Tools) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// SawUser reports whether a user message containing text reached the model.
func (r Request) SawUser(text string) bool {
	return slices.ContainsFunc(r.Users, func(u string) bool { return strings.Contains(u, text) })
}

func (f *FakeModel) serve(w http.ResponseWriter, r *http.Request) {
	var req Request
	var stream bool
	var err error
	switch model, method, isGemini := geminiPath(r.URL.Path); {
	case r.URL.Path == "/v1/chat/completions":
		req, stream, err = decodeOpenAI(r)
	case r.URL.Path == "/v1/responses":
		req, stream, err = decodeResponses(r)
	case r.URL.Path == "/v1/messages":
		req, stream, err = decodeAnthropic(r)
	case isGemini:
		req, err = decodeGemini(r, model)
		stream = method == "streamGenerateContent"
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, h := range []string{"Authorization", "x-api-key", "x-goog-api-key"} {
		if req.Auth = r.Header.Get(h); req.Auth != "" {
			break
		}
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	// Only a scripted task answer is held: side requests without tools
	// (titles, summaries) answer at once.
	hold := f.Hold != nil && !f.held && len(req.Tools) > 0
	if hold {
		f.held = true
	}
	f.mu.Unlock()
	if hold {
		<-f.Hold
	}

	a := answer{text: FirstAnswer, toolCall: !req.ToolResult, tool: f.shellTool, args: shellArguments(f.ShellArg, f.Command, f.ShellInput)}
	if f.AskTool != "" {
		a.tool, a.args = f.AskTool, askArguments(f.AskInput)
	}
	if req.ToolResult {
		a.text = FinalPrefix + strings.Join(req.Users, " | ")
		if len(req.ToolResults) > 0 {
			a.text += " | tool: " + strings.Join(req.ToolResults, " | ")
		}
	}
	if len(req.Tools) == 0 {
		a.toolCall = false
	}
	switch {
	case req.API == "anthropic":
		a.anthropic(w, stream)
	case req.API == "gemini":
		a.gemini(w, stream)
	case r.URL.Path == "/v1/responses":
		a.responses(w, stream)
	default:
		a.openAI(w, stream)
	}
}

// geminiPath splits /v1beta/models/<model>:<method> of a Gemini generateContent call.
func geminiPath(path string) (model, method string, ok bool) {
	rest, found := strings.CutPrefix(path, "/v1beta/models/")
	if !found {
		return "", "", false
	}
	model, method, found = strings.Cut(rest, ":")
	return model, method, found && (method == "generateContent" || method == "streamGenerateContent")
}

// decodeGemini reads a generateContent request. Antigravity answers a tool
// call with a functionResponse in a "model" turn, so a tool result is any
// functionResponse, whoever sent it; user text is what a user turn holds,
// without the CLI's <USER_REQUEST> wrapper.
func decodeGemini(r *http.Request, model string) (Request, error) {
	var body struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				Text             string          `json:"text"`
				FunctionResponse json.RawMessage `json:"functionResponse"`
			} `json:"parts"`
		} `json:"contents"`
		Tools []struct {
			FunctionDeclarations []struct {
				Name string `json:"name"`
			} `json:"functionDeclarations"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return Request{}, err
	}
	req := Request{API: "gemini", Model: model}
	for _, t := range body.Tools {
		for _, d := range t.FunctionDeclarations {
			req.Tools = append(req.Tools, d.Name)
		}
	}
	for _, c := range body.Contents {
		var texts []string
		for _, p := range c.Parts {
			if len(p.FunctionResponse) > 0 {
				req.ToolResult = true
				var fr struct {
					Response json.RawMessage `json:"response"`
				}
				_ = json.Unmarshal(p.FunctionResponse, &fr)
				req.ToolResults = append(req.ToolResults, string(fr.Response))
			}
			if c.Role == "user" && p.Text != "" {
				texts = append(texts, userRequest(p.Text))
			}
		}
		if len(texts) > 0 {
			req.Users = append(req.Users, strings.Join(texts, "\n"))
		}
	}
	return req, nil
}

// userRequest is the text inside the <USER_REQUEST> tags Antigravity wraps a message in.
func userRequest(text string) string {
	_, rest, found := strings.Cut(text, "<USER_REQUEST>\n")
	if !found {
		return text
	}
	inner, _, _ := strings.Cut(rest, "\n</USER_REQUEST>")
	return inner
}

func decodeOpenAI(r *http.Request) (Request, bool, error) {
	var body struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return Request{}, false, err
	}
	req := Request{API: "openai", Model: body.Model}
	for _, t := range body.Tools {
		req.Tools = append(req.Tools, t.Function.Name)
	}
	for _, m := range body.Messages {
		switch m.Role {
		case "user":
			req.Users = append(req.Users, contentText(m.Content))
		case "tool":
			req.ToolResult = true
			req.ToolResults = append(req.ToolResults, contentText(m.Content))
		}
	}
	return req, body.Stream, nil
}

// decodeResponses reads an OpenAI Responses request. Function and custom
// tools are listed by name, those grouped in a namespace (Codex groups an MCP
// server's tools) as namespace__name; tool results are function_call_output
// items.
func decodeResponses(r *http.Request) (Request, bool, error) {
	type tool struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Tools []tool `json:"tools"`
	}
	var body struct {
		Model  string          `json:"model"`
		Stream bool            `json:"stream"`
		Input  json.RawMessage `json:"input"`
		Tools  []tool          `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return Request{}, false, err
	}
	req := Request{API: "openai", Model: body.Model}
	var names func(prefix string, ts []tool)
	names = func(prefix string, ts []tool) {
		for _, t := range ts {
			switch {
			case t.Type == "namespace":
				names(prefix+t.Name+"__", t.Tools)
			case t.Name != "":
				req.Tools = append(req.Tools, prefix+t.Name)
			}
		}
	}
	names("", body.Tools)
	var text string
	if json.Unmarshal(body.Input, &text) == nil {
		req.Users = append(req.Users, text)
		return req, body.Stream, nil
	}
	var items []struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(body.Input, &items); err != nil {
		return Request{}, false, err
	}
	for _, it := range items {
		switch {
		case it.Type == "function_call_output" || it.Type == "custom_tool_call_output":
			req.ToolResult = true
			req.ToolResults = append(req.ToolResults, contentText(it.Output))
		case (it.Type == "message" || it.Type == "") && it.Role == "user":
			req.Users = append(req.Users, contentText(it.Content))
		}
	}
	return req, body.Stream, nil
}

func decodeAnthropic(r *http.Request) (Request, bool, error) {
	var body struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return Request{}, false, err
	}
	req := Request{API: "anthropic", Model: body.Model}
	for _, t := range body.Tools {
		req.Tools = append(req.Tools, t.Name)
	}
	for _, m := range body.Messages {
		// Claude Code delivers a message the user sent mid-turn as a system
		// entry after the tool result.
		if m.Role != "user" && m.Role != "system" {
			continue
		}
		var blocks []struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			req.Users = append(req.Users, contentText(m.Content))
			continue
		}
		var texts []string
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				req.ToolResult = true
				req.ToolResults = append(req.ToolResults, contentText(b.Content))
			case "text":
				texts = append(texts, b.Text)
			}
		}
		if len(texts) > 0 {
			req.Users = append(req.Users, strings.Join(texts, "\n"))
		}
	}
	return req, body.Stream, nil
}

// answer is one scripted model answer.
type answer struct {
	text     string
	toolCall bool
	tool     string // the tool the answer calls
	args     string // its arguments, JSON
}

func shellArguments(arg, command string, input func(command string) map[string]any) string {
	if command == "" {
		command = ShellCommand
	}
	if input != nil {
		b, _ := json.Marshal(input(command))
		return string(b)
	}
	if arg == "" {
		arg = "command"
	}
	b, _ := json.Marshal(map[string]string{arg: command})
	return string(b)
}

func askArguments(input func(question string) map[string]any) string {
	if input != nil {
		b, _ := json.Marshal(input(AskQuestion))
		return string(b)
	}
	b, _ := json.Marshal(map[string]string{"question": AskQuestion})
	return string(b)
}

func (a answer) openAI(w http.ResponseWriter, stream bool) {
	finish := "stop"
	if a.toolCall {
		finish = "tool_calls"
	}
	usage := map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}
	if !stream {
		msg := map[string]any{"role": "assistant", "content": a.text}
		if a.toolCall {
			msg["tool_calls"] = []any{map[string]any{"id": ToolCallID, "type": "function",
				"function": map[string]any{"name": a.tool, "arguments": a.args}}}
		}
		writeJSON(w, map[string]any{"id": "c1", "object": "chat.completion", "model": "fake",
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	send := sse(w, false)
	choice := func(delta map[string]any, finish any) map[string]any {
		return map[string]any{"id": "c1", "object": "chat.completion.chunk", "model": "fake",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	send("", choice(map[string]any{"role": "assistant", "content": a.text}, nil))
	if a.toolCall {
		send("", choice(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": ToolCallID, "type": "function",
			"function": map[string]any{"name": a.tool, "arguments": a.args}}}}, nil))
	}
	send("", choice(map[string]any{}, finish))
	send("", map[string]any{"id": "c1", "object": "chat.completion.chunk", "choices": []any{}, "usage": usage})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

// responses writes the answer as an OpenAI Responses response: an assistant
// message and, for a tool call, a function_call item.
func (a answer) responses(w http.ResponseWriter, stream bool) {
	usage := map[string]any{"input_tokens": 100, "output_tokens": 20, "total_tokens": 120,
		"input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}}
	message := func(status string, content []any) map[string]any {
		return map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "status": status, "content": content}
	}
	text := []any{map[string]any{"type": "output_text", "text": a.text, "annotations": []any{}}}
	output := []any{message("completed", text)}
	call := map[string]any{"type": "function_call", "id": "fc_1", "call_id": ToolCallID, "name": a.tool, "arguments": a.args, "status": "completed"}
	if i := strings.LastIndex(a.tool, "__"); i > 0 && strings.HasPrefix(a.tool, "mcp__") {
		// An MCP server's tool is a function of the namespace of its server.
		call["namespace"], call["name"] = a.tool[:i], a.tool[i+2:]
	}
	if a.toolCall {
		output = append(output, call)
	}
	response := func(status string, out []any) map[string]any {
		r := map[string]any{"id": "resp_1", "object": "response", "status": status, "model": "fake", "output": out}
		if status == "completed" {
			r["usage"] = usage
		}
		return r
	}
	if !stream {
		writeJSON(w, response("completed", output))
		return
	}
	send := sse(w, true)
	send("response.created", map[string]any{"type": "response.created", "response": response("in_progress", []any{})})
	send("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": message("in_progress", []any{})})
	send("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": a.text})
	send("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": output[0]})
	if a.toolCall {
		send("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 1, "item": call})
		send("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 1, "item": call})
	}
	send("response.completed", map[string]any{"type": "response.completed", "response": response("completed", output)})
}

func (a answer) anthropic(w http.ResponseWriter, stream bool) {
	stop := "end_turn"
	content := []any{map[string]any{"type": "text", "text": a.text}}
	if a.toolCall {
		stop = "tool_use"
		var input map[string]string
		_ = json.Unmarshal([]byte(a.args), &input)
		content = append(content, map[string]any{"type": "tool_use", "id": ToolCallID, "name": a.tool, "input": input})
	}
	if !stream {
		writeJSON(w, map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "fake", "content": content,
			"stop_reason": stop, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 100, "output_tokens": 20}})
		return
	}
	send := sse(w, true)
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message",
		"role": "assistant", "model": "fake", "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 1}}})
	send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": a.text}})
	send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	if a.toolCall {
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 1,
			"content_block": map[string]any{"type": "tool_use", "id": ToolCallID, "name": a.tool, "input": map[string]any{}}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 1,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": a.args}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 1})
	}
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 20}})
	send("message_stop", map[string]any{"type": "message_stop"})
}

// gemini answers a generateContent call; a streamed answer is one server-sent
// chunk, as the Gemini API streams a short answer.
func (a answer) gemini(w http.ResponseWriter, stream bool) {
	parts := []any{map[string]any{"text": a.text}}
	if a.toolCall {
		var args map[string]any
		_ = json.Unmarshal([]byte(a.args), &args)
		parts = append(parts, map[string]any{"functionCall": map[string]any{"id": ToolCallID, "name": a.tool, "args": args}})
	}
	body := map[string]any{
		"candidates":    []any{map[string]any{"index": 0, "finishReason": "STOP", "content": map[string]any{"role": "model", "parts": parts}}},
		"usageMetadata": map[string]any{"promptTokenCount": 100, "candidatesTokenCount": 20, "totalTokenCount": 120},
		"modelVersion":  "fake",
	}
	if !stream {
		writeJSON(w, body)
		return
	}
	sse(w, false)("", body)
}

// sse starts an event stream; named events carry an event: line.
func sse(w http.ResponseWriter, named bool) func(event string, v any) {
	w.Header().Set("Content-Type", "text/event-stream")
	return func(event string, v any) {
		b, _ := json.Marshal(v)
		if named {
			_, _ = fmt.Fprintf(w, "event: %s\n", event)
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		w.(http.Flusher).Flush()
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// contentText flattens a message's content, a string or an array of parts.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return string(raw)
	}
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Type == "text" || p.Type == "input_text" || p.Type == "output_text" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}
