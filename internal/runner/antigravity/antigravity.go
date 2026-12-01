// Package antigravity drives Google's Antigravity CLI (agy) headlessly through
// its stream-json protocol on stdin/stdout and normalizes its output for the
// runner (D168).
//
// One process serves the whole session: every message is a "user" line on
// stdin and every turn ends with its own "result" line. A message sent while
// a turn runs waits in the CLI's queue and starts the next turn, so a steer
// takes effect at a turn boundary. When every message has been answered the
// runner closes stdin and the CLI exits.
//
// Headless mode refuses an action nothing approved, ends the turn there and
// still reports SUCCESS and exits 0. The adapter approves the role's tools up
// front (tools.go). The other harnesses return a refused action to the model
// as a tool error; here the adapter tells the model in a follow-up message of
// the same session (recovery.go), and reports a refusal that persists after a
// few of them as a failure.
package antigravity

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
)

// Harness starts Antigravity sessions. The zero value runs "agy" from PATH.
type Harness struct {
	// Binary is the agy executable; default "agy".
	Binary string
	// KillGrace is how long a stop waits after SIGTERM before SIGKILL; default 5s.
	KillGrace time.Duration
	// ShutdownGrace is how long agy may take to exit after its stdin closes
	// before it is stopped; default 30s.
	ShutdownGrace time.Duration
}

var _ runner.Harness = (*Harness)(nil)

// Start writes the session's configuration and launches agy.
func (h *Harness) Start(ctx context.Context, cfg runner.SessionConfig, emit runner.Emit) (runner.Session, error) {
	bin := cmp.Or(h.Binary, "agy")
	args, err := Args(cfg)
	if err != nil {
		return nil, err
	}
	env, err := environment(cfg)
	if err != nil {
		return nil, err
	}
	home, err := homeDir(cfg)
	if err != nil {
		return nil, err
	}
	cleanup, err := writeConfig(cfg, home)
	if err != nil {
		return nil, err
	}

	// ctx is the session context; it is not canceled, Abort stops the process.
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cfg.Workdir
	cmd.Env = os.Environ()
	all := maps.Clone(cfg.Env)
	if all == nil {
		all = map[string]string{}
	}
	maps.Copy(all, env)
	for _, k := range slices.Sorted(maps.Keys(all)) {
		cmd.Env = append(cmd.Env, k+"="+all[k])
	}
	runner.SetProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("antigravity: stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("antigravity: stdout: %w", err)
	}
	stderr := runner.NewTailBuffer(8 << 10)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		cleanup()
		return nil, fmt.Errorf("antigravity: start %s: %w", bin, err)
	}

	s := &session{cmd: cmd, stdin: stdin, emit: emit, tr: newTranslator(emit), stderr: stderr, cleanup: cleanup,
		killGrace: cmp.Or(h.KillGrace, 5*time.Second), shutdownGrace: cmp.Or(h.ShutdownGrace, 30*time.Second), done: make(chan struct{}), shell: readOnlyShell(cfg.AllowedTools)}
	readDone := make(chan struct{})
	go s.read(stdout, readDone)
	go s.wait(readDone)
	return s, nil
}

type session struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	emit          runner.Emit
	tr            *translator // read goroutine only, until readDone
	stderr        *runner.TailBuffer
	cleanup       func()
	killGrace     time.Duration
	shutdownGrace time.Duration
	done          chan struct{}
	shell         string // what a read-only shell may run, for recovery messages

	mu          sync.Mutex
	written     int  // messages sent
	answered    int  // turns finished (result lines)
	inputClosed bool // no more input: the session ended, or every message was answered
	succeeded   bool // every message was answered and none failed
	failReason  string
	seenDenied  []string // the refusals the last refused turn listed
	recoveries  int      // follow-ups sent since the last turn that was not refused
	abortStatus runner.DoneStatus
	abortReason string
}

// userMessage is one stream-json input line.
func userMessage(text string) ([]byte, error) {
	line, err := json.Marshal(map[string]any{"event": "user", "message": map[string]any{"content": text}})
	return append(line, '\n'), err
}

// Send hands a message to agy. The first is the task; later ones queue behind
// the running turn and start the next one.
func (s *session) Send(text string) error {
	line, err := userMessage(text)
	if err != nil {
		return fmt.Errorf("antigravity: encode message: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inputClosed {
		return runner.ErrSessionFinished
	}
	if _, err := s.stdin.Write(line); err != nil {
		return fmt.Errorf("antigravity: write message: %w", err)
	}
	s.written++
	return nil
}

// turnEnded handles a finished turn: a failed one ends the session, and the
// answer to the last message closes stdin, which lets agy exit.
func (s *session) turnEnded(res *turnResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered++
	// denied_actions keeps listing a refusal after the turn it happened in;
	// only a refused step or a new entry is a refusal of this turn.
	if len(res.denied) > 0 && !res.refused && slices.Equal(res.denied, s.seenDenied) {
		res.denied = nil
	}
	if len(res.denied) > 0 {
		s.seenDenied = res.denied
	}
	if len(res.denied) > 0 && s.failReason == "" && s.abortStatus == "" && !s.inputClosed {
		// The CLI ends the turn at an action nothing approved. Tell the model,
		// as the other harnesses do with a tool error, and let it carry on.
		if s.recoveries < maxRecoveries && s.sendRecoveryLocked(res) {
			return
		}
		s.failLocked(fmt.Sprintf("%s (after %d recoveries)", res.failure(), s.recoveries))
		return
	}
	s.recoveries = 0
	if reason := res.failure(); reason != "" {
		s.failLocked(reason)
		return
	}
	if s.answered >= s.written && !s.inputClosed {
		s.inputClosed, s.succeeded = true, true
		_ = s.stdin.Close()
		go s.stopAfter(s.shutdownGrace)
	}
}

// sendRecoveryLocked queues the follow-up message for a refused action and
// reports whether it was written.
func (s *session) sendRecoveryLocked(res *turnResult) bool {
	line, err := userMessage(recoveryMessage(res, s.shell))
	if err != nil {
		return false
	}
	if _, err := s.stdin.Write(line); err != nil {
		return false
	}
	s.written++
	s.recoveries++
	return true
}

// failLocked ends the session as failed; messages still queued are dropped.
func (s *session) failLocked(reason string) {
	if s.failReason != "" || s.abortStatus != "" {
		return
	}
	s.failReason = reason
	s.inputClosed = true
	_ = s.stdin.Close()
	go s.stopAfter(0)
}

// stopAfter stops agy's process group unless it exited within d.
func (s *session) stopAfter(d time.Duration) {
	if d > 0 {
		select {
		case <-s.done:
			return
		case <-time.After(d):
		}
	}
	s.terminate()
}

// terminate stops agy's process group, then kills it after the grace period.
func (s *session) terminate() {
	runner.TerminateGroup(s.cmd)
	go func() {
		select {
		case <-s.done:
		case <-time.After(s.killGrace):
			runner.KillGroup(s.cmd)
		}
	}()
}

func (s *session) Abort(status runner.DoneStatus, reason string) {
	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return
	default:
	}
	if s.abortStatus != "" {
		s.mu.Unlock()
		return
	}
	s.abortStatus, s.abortReason = status, reason
	s.inputClosed = true
	_ = s.stdin.Close()
	s.mu.Unlock()
	s.terminate()
}

func (s *session) Done() <-chan struct{} { return s.done }

func (s *session) read(stdout io.Reader, readDone chan<- struct{}) {
	defer close(readDone)
	r := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if res := s.tr.handle(line); res != nil {
				s.turnEnded(res)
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

// wait reaps the process and emits the final done event.
func (s *session) wait(readDone <-chan struct{}) {
	<-readDone
	waitErr := s.cmd.Wait()

	s.mu.Lock()
	s.inputClosed = true
	done := runner.Done{ExitCode: s.cmd.ProcessState.ExitCode(), HarnessSessionID: s.tr.sessionID}
	if s.tr.last != nil {
		done.Result = s.tr.last.text
	}
	var unclean error
	switch {
	case s.abortStatus != "":
		done.Status, done.Reason = s.abortStatus, s.abortReason
	case s.failReason != "":
		done.Status, done.Reason = runner.DoneFailed, s.failReason
	case s.succeeded:
		// It answered everything; the work is still pushed if it did not exit cleanly.
		done.Status = runner.DoneSucceeded
		unclean = waitErr
	case s.written == 0:
		done.Status, done.Reason = runner.DoneFailed, "harness exited before receiving a prompt"
	case waitErr != nil:
		done.Status, done.Reason = runner.DoneFailed, fmt.Sprintf("harness exited: %v", waitErr)
	default:
		done.Status, done.Reason = runner.DoneFailed, fmt.Sprintf("harness exited with %d unanswered message(s)", s.written-s.answered)
	}
	s.mu.Unlock()

	if unclean != nil {
		s.emit(domain.EventError, runner.Error{Message: "harness exited uncleanly after finishing", Detail: unclean.Error()})
	}
	if done.Status == runner.DoneFailed {
		if tail := s.stderr.String(); tail != "" {
			s.emit(domain.EventError, runner.Error{Message: "harness stderr", Detail: tail})
		}
	}
	s.cleanup()
	s.emit(domain.EventDone, done)
	close(s.done)
}
