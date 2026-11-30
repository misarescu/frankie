package antigravity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/runnertest"
)

// The behaviors every adapter shares, run against the real agy binary, are in
// conformance_test.go. These are the adapter's own, run against a script that
// stands in for agy where the real one cannot be made to misbehave.

// fakeAgy writes a script that reads one message and then prints lines.
func fakeAgy(t *testing.T, lines ...string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("#!/bin/sh\nread -r first\n")
	for _, l := range lines {
		b.WriteString("printf '%s\\n' '" + l + "'\n")
	}
	b.WriteString("cat >/dev/null\n") // exits when stdin closes
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// run starts a session on a fake agy, sends the task and waits for the end.
func run(t *testing.T, bin string) (runner.Done, []runnertest.Event) {
	t.Helper()
	rec := &runnertest.Recorder{}
	cfg := runner.SessionConfig{Workdir: t.TempDir(), Model: "m", Env: runnertest.HomeEnv(t), Gateway: testGateway}
	s, err := (&Harness{Binary: bin, KillGrace: time.Second}).Start(t.Context(), cfg, rec.Emit)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send("do it"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-time.After(30 * time.Second):
		s.Abort(runner.DoneAborted, "test timeout")
		t.Fatalf("the session did not end; events: %+v", rec.All())
	}
	return rec.Done(t), rec.All()
}

// D168: headless mode ends the turn at an action nothing approved, says
// SUCCESS and exits 0; that is a failure, with the refusal as its reason.
func TestRefusedActionFailsTheSession(t *testing.T) {
	bin := fakeAgy(t,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","error":{"type":"TOOL_ERROR","message":"user denied permission"}}}}`,
		`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"Writing.\n","num_turns":1,"denied_actions":[{"action":"command","display_name":"Bash"}]}}`)
	d, _ := run(t, bin)
	if d.Status != runner.DoneFailed || !strings.Contains(d.Reason, "refused an action nothing approved: command (Bash)") || d.HarnessSessionID != "c1" {
		t.Errorf("done = %+v", d)
	}
}

func TestErrorResultFailsTheSession(t *testing.T) {
	bin := fakeAgy(t, `{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"invalid model selection","response":"","num_turns":0}}`)
	d, _ := run(t, bin)
	if d.Status != runner.DoneFailed || !strings.Contains(d.Reason, "ERROR: invalid model selection") {
		t.Errorf("done = %+v", d)
	}
}

func TestSuccessfulSessionEndsOnItsResult(t *testing.T) {
	bin := fakeAgy(t,
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"All done.\n"}}`,
		`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"All done.\n","num_turns":1,"usage":{"input_tokens":5,"output_tokens":2}}}`)
	d, events := run(t, bin)
	if d.Status != runner.DoneSucceeded || d.Result != "All done." || d.ExitCode != 0 {
		t.Errorf("done = %+v", d)
	}
	for _, e := range events {
		if e.Type == domain.EventError {
			t.Errorf("a clean session reported %+v", e)
		}
	}
}

func TestExitBeforeAnAnswerFails(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho broken >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := &runnertest.Recorder{}
	cfg := runner.SessionConfig{Workdir: t.TempDir(), Model: "m", Env: runnertest.HomeEnv(t), Gateway: testGateway}
	s, err := (&Harness{Binary: bin}).Start(t.Context(), cfg, rec.Emit)
	if err != nil {
		t.Fatal(err)
	}
	<-s.Done()
	d := rec.Done(t)
	if d.Status != runner.DoneFailed || d.ExitCode != 3 || !strings.Contains(d.Reason, "before receiving a prompt") {
		t.Errorf("done = %+v", d)
	}
	var stderr string
	for _, e := range rec.All() {
		if p, ok := e.Payload.(runner.Error); ok && p.Message == "harness stderr" {
			stderr = p.Detail
		}
	}
	if !strings.Contains(stderr, "broken") {
		t.Errorf("the failure lacks the harness's stderr: %q", stderr)
	}
}

func TestStartFails(t *testing.T) {
	home := runnertest.HomeEnv(t)
	tests := []struct {
		name string
		cfg  runner.SessionConfig
		want string
	}{
		{"without a gateway", runner.SessionConfig{Model: "m", Env: home}, "gateway"},
		{"on another API", runner.SessionConfig{Model: "m", Env: home, Gateway: runner.Gateway{BaseURL: "http://gw", API: runner.ModelAPIOpenAI}}, "Gemini API only"},
		{"without a model", runner.SessionConfig{Env: home, Gateway: testGateway}, "not a Gemini model id"},
		{"with a tool it cannot give", runner.SessionConfig{Model: "m", Env: home, Gateway: testGateway, AllowedTools: []string{"kubectl"}}, "unknown tool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.Workdir = t.TempDir()
			_, err := (&Harness{Binary: "/does/not/matter"}).Start(t.Context(), tt.cfg, func(domain.EventType, any) {})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("when the binary is missing the configuration is not left behind", func(t *testing.T) {
		cfg := runner.SessionConfig{Workdir: t.TempDir(), Model: "m", Env: home, Gateway: testGateway}
		if _, err := (&Harness{Binary: "/does/not/exist"}).Start(t.Context(), cfg, func(domain.EventType, any) {}); err == nil {
			t.Fatal("started")
		}
		if _, err := os.Stat(filepath.Join(home["HOME"], settingsPath)); !os.IsNotExist(err) {
			t.Errorf("settings.json left behind: %v", err)
		}
	})
}

// The agent's files are the whole workspace diff the runner commits: a
// session adds nothing of its own to it (the CLI keeps its state in the home
// directory).
func TestSessionLeavesOnlyTheAgentsFiles(t *testing.T) {
	bin := runnertest.Binary(t, "agy")
	f := runnertest.NewFakeModel(t, shellTool)
	f.ShellInput = shellInput
	work := t.TempDir()
	rec := &runnertest.Recorder{}
	cfg := runner.SessionConfig{
		Workdir: work, Model: "fake-model", Env: runnertest.PodEnv(t),
		Gateway: runner.Gateway{BaseURL: f.URL(), APIKey: "sk", API: runner.ModelAPIGemini},
	}
	s, err := (&Harness{Binary: bin, KillGrace: 2 * time.Second}).Start(t.Context(), cfg, rec.Emit)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send("Create hello.txt"); err != nil {
		t.Fatal(err)
	}
	<-s.Done()
	if d := rec.Done(t); d.Status != runner.DoneSucceeded {
		t.Fatalf("done = %+v", d)
	}
	entries, err := os.ReadDir(work)
	if err != nil || len(entries) != 1 || entries[0].Name() != "hello.txt" {
		t.Errorf("workspace = %v, %v", entries, err)
	}
}
