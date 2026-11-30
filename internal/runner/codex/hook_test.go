package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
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
	return resp.StatusCode, string(b)
}

func TestCheckerDecides(t *testing.T) {
	rec := &runnertest.Recorder{}
	c, url, err := newChecker(runner.ReadOnlyCommands, rec.Emit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)

	call := func(tool, command string) string {
		_, body := post(t, url, fmt.Sprintf(`{"tool_name":%q,"tool_use_id":"call_9","tool_input":{"command":%q}}`, tool, command))
		return body
	}
	for _, allowed := range []struct{ tool, command string }{
		{"Bash", "git diff --stat | head -5"},
		{"mcp__frankie__ask_human", ""},
	} {
		if body := call(allowed.tool, allowed.command); body != "{}" {
			t.Errorf("%s %q: %s, want it allowed", allowed.tool, allowed.command, body)
		}
	}
	if n := len(rec.All()); n != 0 {
		t.Errorf("allowed calls emitted %d events: the harness reports them itself", n)
	}

	for _, refused := range []struct{ tool, command string }{
		{"Bash", "echo hello > hello.txt"},
		{"apply_patch", ""},
		{"view_image", ""},
	} {
		body := call(refused.tool, refused.command)
		if !strings.Contains(body, `"permissionDecision":"deny"`) || !strings.Contains(body, `"hookEventName":"PreToolUse"`) {
			t.Errorf("%s %q: %s, want it refused", refused.tool, refused.command, body)
		}
	}
	ev := rec.All()
	if len(ev) != 6 {
		t.Fatalf("events = %+v", ev)
	}
	if c, ok := ev[0].Payload.(runner.ToolCall); !ok || c.ID != "call_9" || c.Name != shellTool || shellInput(c.Input) != "echo hello > hello.txt" {
		t.Errorf("refused shell call = %+v", ev[0].Payload)
	}
	if o, ok := ev[1].Payload.(runner.CommandOutput); !ok || o.ToolCallID != "call_9" || !o.IsError || !strings.Contains(o.Output, "read-only") {
		t.Errorf("refusal = %+v", ev[1].Payload)
	}
	if r, ok := ev[3].Payload.(runner.ToolResult); !ok || r.Name != "apply_patch" || !r.IsError || ev[2].Type != domain.EventToolCall {
		t.Errorf("refused tool = %+v, %+v", ev[2], ev[3])
	}
	if status, _ := post(t, url, `{`); status != http.StatusBadRequest {
		t.Errorf("malformed call answered %d", status)
	}
}

// A hook that fails does not stop a tool call in Codex: only exit status 2
// does. So a checker that cannot be reached must end the script in status 2.
func TestHookScriptRefusesWhenTheCheckerIsGone(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not on PATH")
	}
	c, url, err := newChecker(runner.ReadOnlyCommands, func(domain.EventType, any) {})
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "pretooluse.sh")
	if err := os.WriteFile(script, []byte(fmt.Sprintf(hookScript, url)), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func() (string, int) {
		cmd := exec.CommandContext(context.Background(), script)
		cmd.Stdin = strings.NewReader(`{"tool_name":"Bash","tool_use_id":"c","tool_input":{"command":"ls"}}`)
		cmd.Env = append(os.Environ(), "HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9") // the check must not go through a proxy
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	if out, code := run(); code != 0 || out != "{}" {
		t.Errorf("with the checker up: status %d, output %q", code, out)
	}
	c.close()
	if _, code := run(); code != 2 {
		t.Errorf("with the checker gone: status %d, want 2", code)
	}
}
