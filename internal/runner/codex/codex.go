// Package codex drives the OpenAI Codex CLI headlessly through `codex exec
// --json` (JSONL events on stdout, the prompt on stdin) and normalizes its
// events for the runner (docs/spec/04, D167).
//
// codex exec runs one turn per process and takes no input while it runs. The
// task is the first process's prompt. A steering message interrupts the
// running process (SIGINT) once its tool calls have finished, which is the
// next point before a model call, and resumes the same Codex thread in a new
// process (`codex exec resume`) with the message as its prompt; Codex tells
// the model the previous turn was interrupted. The session ends when a
// process completes its turn and no message is waiting.
package codex

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
)

// Harness starts Codex sessions. The zero value runs "codex" from PATH.
type Harness struct {
	// Binary is the codex executable; default "codex".
	Binary string
	// KillGrace is how long a stop waits after the first signal before the
	// next (SIGINT, SIGTERM, SIGKILL); default 5s.
	KillGrace time.Duration
	// ShutdownGrace is how long codex may take to exit after it completed its
	// turn before it is terminated; default 30s.
	ShutdownGrace time.Duration
	// TempDir holds each session's Codex home, outside the workspace so it is
	// never committed; default os.TempDir().
	TempDir string
}

var _ runner.Harness = (*Harness)(nil)

// Start prepares a session: Codex's home with its configuration, and for a
// read-only role the checker its hook asks. Codex itself starts with the
// task, because `codex exec` takes its prompt when it starts.
func (h *Harness) Start(ctx context.Context, cfg runner.SessionConfig, emit runner.Emit) (runner.Session, error) {
	bin := cmp.Or(h.Binary, "codex")
	mode, err := shellFor(cfg.AllowedTools)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(h.TempDir, "frankie-codex-")
	if err != nil {
		return nil, fmt.Errorf("codex: temp dir: %w", err)
	}
	s := &session{
		ctx: ctx, bin: bin, cfg: cfg, dir: dir, emit: emit, hook: mode == shellReadOnly,
		killGrace:     cmp.Or(h.KillGrace, 5*time.Second),
		shutdownGrace: cmp.Or(h.ShutdownGrace, 30*time.Second),
		done:          make(chan struct{}),
	}
	if err := s.prepare(ctx); err != nil {
		s.cleanup()
		return nil, err
	}
	return s, nil
}

// prepare writes the session's Codex home and builds its environment.
func (s *session) prepare(ctx context.Context) error {
	env := os.Environ()
	for _, k := range slices.Sorted(maps.Keys(s.cfg.Env)) {
		env = append(env, k+"="+s.cfg.Env[k])
	}
	env = append(env, "CODEX_HOME="+s.dir)
	cat, err := catalog(ctx, s.bin, env, s.cfg.Model)
	if err != nil {
		return err
	}
	files := sessionFiles{catalog: filepath.Join(s.dir, "catalog.json")}
	if err := os.WriteFile(files.catalog, cat, 0o600); err != nil {
		return fmt.Errorf("codex: model catalog: %w", err)
	}
	if s.hook {
		chk, url, err := newChecker(runner.ReadOnlyCommands, s.emit)
		if err != nil {
			return err
		}
		s.checker = chk
		files.hook = filepath.Join(s.dir, "pretooluse.sh")
		if err := os.WriteFile(files.hook, []byte(fmt.Sprintf(hookScript, url)), 0o700); err != nil {
			return fmt.Errorf("codex: read-only hook: %w", err)
		}
	}
	conf, err := Config(s.cfg, files)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.dir, "config.toml"), conf, 0o600); err != nil {
		return fmt.Errorf("codex: config.toml: %w", err)
	}
	// The key is in the environment only, never on disk.
	s.env = append(env, keyEnv+"="+s.cfg.Gateway.APIKey)
	return nil
}

// session is one Codex session: a task, then the steering messages sent
// while it runs, handled by one process after another.
type session struct {
	// ctx is the context Start was given: the runner's, not canceled while the
	// session runs (Abort stops the process).
	ctx           context.Context
	bin           string
	cfg           runner.SessionConfig
	dir           string
	env           []string
	hook          bool
	checker       *checker
	emit          runner.Emit
	killGrace     time.Duration
	shutdownGrace time.Duration
	done          chan struct{}

	mu       sync.Mutex
	proc     *proc    // the running process
	runs     int      // processes started
	pending  []string // steering messages no process has received
	threadID string   // Codex's ID for the session, from the first process
	totals   runner.TokenUsage
	lastText string
	finished bool // no more input; the done event is, or is about to be, emitted
	// The abort that ended the session.
	abortStatus runner.DoneStatus
	abortReason string
}

// proc is one codex process.
type proc struct {
	cmd      *exec.Cmd
	stderr   *runner.TailBuffer
	tr       *translator
	exited   chan struct{} // closed once the process was reaped
	readDone chan struct{}
	// The translator's view, updated under session.mu.
	inflight    int
	turnDone    bool
	interrupted bool
	shutdown    bool // a timer ends the process if it lingers after its turn
	stopOnce    sync.Once
}

// Send hands a message to Codex. The first is the task; later ones steer the
// session: the running process is interrupted once its tool calls have
// finished, and a new one resumes the session with the messages.
func (s *session) Send(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return runner.ErrSessionFinished
	}
	if s.runs == 0 {
		err := s.startLocked(text)
		if err != nil {
			s.finishLocked(runner.Done{Status: runner.DoneFailed, Reason: err.Error()})
		}
		return err
	}
	s.pending = append(s.pending, text)
	s.interruptLocked()
	return nil
}

func (s *session) Abort(status runner.DoneStatus, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return
	}
	s.finished, s.abortStatus, s.abortReason = true, status, reason
	s.pending = nil
	if s.proc == nil {
		s.finishLocked(runner.Done{Status: status, Reason: reason})
		return
	}
	s.proc.stop(s.killGrace)
}

func (s *session) Done() <-chan struct{} { return s.done }

// startLocked starts a codex process with a prompt: the task for the first,
// a resume of the thread for the others.
func (s *session) startLocked(prompt string) error {
	thread := s.threadID
	if s.runs > 0 && thread == "" {
		return errors.New("codex: the first process never reported its session, so it cannot be resumed")
	}
	s.runs++
	cmd := exec.CommandContext(s.ctx, s.bin, Args(thread, s.hook)...)
	cmd.Dir, cmd.Env = s.cfg.Workdir, s.env
	runner.SetProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("codex: stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("codex: stdout: %w", err)
	}
	p := &proc{cmd: cmd, stderr: runner.NewTailBuffer(8 << 10), exited: make(chan struct{}), readDone: make(chan struct{})}
	cmd.Stderr = p.stderr
	p.tr = newTranslator(s.emit, s.runs, &s.totals)
	p.tr.onThread = func(id string) { s.update(p, func() { s.threadID = id }) }
	p.tr.onTool = func() { s.update(p, func() { p.inflight = p.tr.inflight }) }
	p.tr.onTurnEnd = func() { s.update(p, func() { p.turnDone = true }) }
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("codex: start %s: %w", s.bin, err)
	}
	s.proc = p
	go func() {
		// The prompt is read once, then stdin is closed so Codex does not wait for more.
		_, _ = io.WriteString(stdin, prompt)
		_ = stdin.Close()
	}()
	go s.read(p, stdout)
	go s.reap(p)
	return nil
}

// update changes the session under its lock, as the process's reader reports
// events, and interrupts the process if a steering message is waiting.
func (s *session) update(p *proc, f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
	if p.turnDone && !p.shutdown {
		// The process is finishing; give it a bounded time to do so.
		p.shutdown = true
		go s.shutdownLater(p)
	}
	s.interruptLocked()
}

// interruptLocked interrupts the running process when a steering message
// waits for it and nothing but the model's next call is left to interrupt:
// Codex is known to the session, no tool call is running, and the turn is
// not over.
func (s *session) interruptLocked() {
	p := s.proc
	if p == nil || len(s.pending) == 0 || s.threadID == "" || p.interrupted || p.turnDone || p.inflight > 0 {
		return
	}
	p.interrupted = true
	_ = p.cmd.Process.Signal(os.Interrupt)
	go func() {
		select {
		case <-p.exited:
		case <-time.After(s.killGrace):
			p.stop(s.killGrace)
		}
	}()
}

// shutdownLater ends a process that completed its turn but does not exit.
func (s *session) shutdownLater(p *proc) {
	select {
	case <-p.exited:
	case <-time.After(s.shutdownGrace):
		p.stop(s.killGrace)
	}
}

// stop terminates the process's group, then kills it after the grace period.
func (p *proc) stop(grace time.Duration) {
	p.stopOnce.Do(func() {
		runner.TerminateGroup(p.cmd)
		go func() {
			select {
			case <-p.exited:
			case <-time.After(grace):
				runner.KillGroup(p.cmd)
			}
		}()
	})
}

// read feeds codex's JSONL events to the translator.
func (s *session) read(p *proc, stdout io.Reader) {
	defer close(p.readDone)
	r := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var rec record
			switch {
			case line[0] != '{':
				// Codex logs some warnings to stdout among the events.
			case json.Unmarshal(line, &rec) != nil:
				s.emit(domain.EventError, runner.Error{Message: "unparseable harness output", Detail: truncate(string(line), 512)})
			default:
				p.tr.handle(rec)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.emit(domain.EventError, runner.Error{Message: "reading harness output", Detail: err.Error()})
			}
			return
		}
	}
}

// reap waits for the process, then starts the next one if a steering message
// is waiting, or ends the session.
func (s *session) reap(p *proc) {
	<-p.readDone
	waitErr := p.cmd.Wait()
	close(p.exited)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.proc = nil
	if p.tr.lastText != "" {
		s.lastText = p.tr.lastText
	}
	done := runner.Done{ExitCode: p.cmd.ProcessState.ExitCode()}
	switch {
	case s.abortStatus != "":
		done.Status, done.Reason = s.abortStatus, s.abortReason
	case len(s.pending) > 0:
		prompt := strings.Join(s.pending, "\n\n")
		s.pending = nil
		if err := s.startLocked(prompt); err != nil {
			done.Status, done.Reason = runner.DoneFailed, err.Error()
			break
		}
		return
	case p.tr.turnDone && p.tr.failure == "":
		done.Status = runner.DoneSucceeded
		if waitErr != nil {
			s.emit(domain.EventError, runner.Error{Message: "harness exited uncleanly after finishing", Detail: waitErr.Error()})
		}
	case p.tr.failure != "":
		done.Status, done.Reason = runner.DoneFailed, "model request failed: "+p.tr.failure
	default:
		done.Status, done.Reason = runner.DoneFailed, fmt.Sprintf("harness exited before completing its turn: %v", waitErr)
	}
	if done.Status == runner.DoneFailed {
		if tail := p.stderr.String(); tail != "" {
			s.emit(domain.EventError, runner.Error{Message: "harness stderr", Detail: tail})
		}
	}
	s.finishLocked(done)
}

// finishLocked emits the done event, which ends the session.
func (s *session) finishLocked(done runner.Done) {
	s.finished = true
	done.HarnessSessionID, done.Result = s.threadID, s.lastText
	s.cleanup()
	s.emit(domain.EventDone, done)
	close(s.done)
}

// cleanup removes the session's Codex home and stops its checker.
func (s *session) cleanup() {
	if s.checker != nil {
		s.checker.close()
	}
	_ = os.RemoveAll(s.dir)
}
