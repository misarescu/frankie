package antigravity

import (
	"os"
	"path/filepath"
	"strconv"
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

// fakeAgy writes a script that answers each message with the lines of its
// turn (the last turn answers every message after it) and appends the
// messages it receives to the returned log file. It exits when stdin closes.
func fakeAgy(t *testing.T, turns ...[]string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "messages.log")
	var b strings.Builder
	b.WriteString("#!/bin/sh\nn=0\nwhile read -r msg; do\nn=$((n+1))\nprintf '%s\\n' \"$msg\" >> '" + log + "'\ncase $n in\n")
	for i, lines := range turns {
		pat := strconv.Itoa(i + 1)
		if i == len(turns)-1 {
			pat = "*"
		}
		b.WriteString(pat + ")\n")
		for _, l := range lines {
			b.WriteString("printf '%s\\n' '" + l + "'\n")
		}
		b.WriteString(";;\n")
	}
	b.WriteString("esac\ndone\n")
	bin = filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// lineCount is how many messages the fake received.
func lineCount(t *testing.T, log string) int {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// run starts a session on a fake agy, sends the task and waits for the end.
func run(t *testing.T, bin string, tools ...string) (runner.Done, []runnertest.Event) {
	t.Helper()
	rec := &runnertest.Recorder{}
	cfg := runner.SessionConfig{Workdir: t.TempDir(), Model: "m", Env: runnertest.HomeEnv(t), Gateway: testGateway, AllowedTools: tools}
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

const (
	refusedStep   = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"find . -name x"},"error":{"type":"TOOL_ERROR","message":"permission check failed for command: user denied permission"}}}}`
	refusedResult = `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"Looking.\n","num_turns":1,"denied_actions":[{"action":"command","display_name":"Bash"}]}}`
	// agy lists a refusal again in the results of later turns.
	staleResult = `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"Done.\n","num_turns":2,"denied_actions":[{"action":"command","display_name":"Bash"}]}}`
	okResult    = `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"Done.\n","num_turns":2}}`
)

// D168: headless mode ends the turn at an action nothing approved, says
// SUCCESS and exits 0. A refusal the model keeps asking for fails the
// session after a bounded number of follow-ups, with the refusal as its reason.
func TestRefusedActionFailsTheSession(t *testing.T) {
	bin, log := fakeAgy(t, []string{refusedStep, refusedResult})
	d, _ := run(t, bin, "read", "bash:readonly")
	if d.Status != runner.DoneFailed || !strings.Contains(d.Reason, "refused an action nothing approved: command (Bash)") ||
		!strings.Contains(d.Reason, "after 3 recoveries") || d.HarnessSessionID != "c1" {
		t.Errorf("done = %+v", d)
	}
	if n := lineCount(t, log); n != 1+maxRecoveries {
		t.Errorf("the harness got %d messages, want the task and %d follow-ups", n, maxRecoveries)
	}
}

// A refusal is told to the model as a follow-up message in the same session,
// which then finishes; the refusal that agy keeps listing does not count again.
func TestRefusedActionRecovers(t *testing.T) {
	bin, log := fakeAgy(t, []string{refusedStep, refusedResult}, []string{staleResult})
	d, _ := run(t, bin, "read", "bash:readonly")
	if d.Status != runner.DoneSucceeded || d.Result != "Done." {
		t.Fatalf("done = %+v", d)
	}
	b, _ := os.ReadFile(log)
	for _, want := range []string{"`find . -name x`", "may only run these shell commands", "git diff", "Continue the task without it"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the follow-up lacks %q: %s", want, b)
		}
	}
	if n := lineCount(t, log); n != 2 {
		t.Errorf("the harness got %d messages, want 2", n)
	}
}

// A role with a free shell has nothing to list; the follow-up still goes out.
func TestRefusedActionRecoversWithoutAShellList(t *testing.T) {
	bin, log := fakeAgy(t, []string{refusedResult}, []string{okResult})
	if d, _ := run(t, bin, "read"); d.Status != runner.DoneSucceeded {
		t.Fatalf("done = %+v", d)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "git diff") || !strings.Contains(string(b), "does not allow it") {
		t.Errorf("follow-up = %s", b)
	}
}

// The recoveries start over after a turn that was not refused.
func TestRecoveriesStartOverAfterAGoodTurn(t *testing.T) {
	var turns [][]string
	for range maxRecoveries {
		turns = append(turns, []string{refusedStep, refusedResult})
	}
	turns = append(turns, []string{okResult})
	bin, _ := fakeAgy(t, turns...)
	if d, _ := run(t, bin, "read", "bash:readonly"); d.Status != runner.DoneSucceeded {
		t.Fatalf("done = %+v", d)
	}
}

func TestErrorResultFailsTheSession(t *testing.T) {
	bin, _ := fakeAgy(t, []string{`{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"invalid model selection","response":"","num_turns":0}}`})
	d, _ := run(t, bin)
	if d.Status != runner.DoneFailed || !strings.Contains(d.Reason, "ERROR: invalid model selection") {
		t.Errorf("done = %+v", d)
	}
}

func TestSuccessfulSessionEndsOnItsResult(t *testing.T) {
	bin, _ := fakeAgy(t, []string{
		`{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"All done.\n"}}`,
		`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"All done.\n","num_turns":1,"usage":{"input_tokens":5,"output_tokens":2}}}`})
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

// The real CLI ends the turn at an off-list command of a read-only role; the
// follow-up message reaches the model in the same session and it finishes.
func TestOffListCommandRecoversWithTheRealCLI(t *testing.T) {
	bin := runnertest.Binary(t, "agy")
	f := runnertest.NewFakeModel(t, shellTool)
	f.ShellInput = shellInput
	f.Command = `find . -name "*AGENT*" -o -name "*CLAUDE*"`
	rec := &runnertest.Recorder{}
	cfg := runner.SessionConfig{
		Workdir: t.TempDir(), Model: "fake-model", Env: runnertest.PodEnv(t),
		AllowedTools: []string{"read", "grep", "glob", "bash:readonly"},
		Gateway:      runner.Gateway{BaseURL: f.URL(), APIKey: "sk", API: runner.ModelAPIGemini},
	}
	s, err := (&Harness{Binary: bin, KillGrace: 2 * time.Second}).Start(t.Context(), cfg, rec.Emit)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send("Review the change"); err != nil {
		t.Fatal(err)
	}
	<-s.Done()
	d := rec.Done(t)
	if d.Status != runner.DoneSucceeded {
		t.Fatalf("done = %+v", d)
	}
	if !strings.Contains(d.Result, "may only run these shell commands") || !strings.Contains(d.Result, "find . -name") {
		t.Errorf("the model did not see the follow-up: %q", d.Result)
	}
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
