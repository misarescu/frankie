package runner

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The browser tool of a Verify session (M20, D248): Microsoft's Playwright MCP
// server, which the verifier image carries with a pinned Chromium behind
// frankie-browser. The runner starts it on a loopback port for the session and
// offers it to the harness as the playwright MCP server, as it does its own
// servers. Every tool takes and returns text: a page is read as an accessibility
// snapshot, so a text-only model drives it, and a screenshot is a file in the
// evidence directory.
const (
	// BrowserServerName is the server's name; the harnesses derive the model's
	// tool names from it (mcp__playwright__browser_snapshot, ...).
	BrowserServerName = "playwright"
	// browserPath is where the server serves streamable HTTP.
	browserPath = "/mcp"
	// EvidenceDir is where the browser saves screenshots and other files, and
	// its working directory: a file named without a directory lands here. It is
	// outside the workspace, which a session never commits (D217).
	EvidenceDir = "/tmp/frankie-evidence"
)

// BrowserToolNames are the tools of the Playwright MCP server (@playwright/mcp
// 0.0.86) a Verify session may use, as the server names them. Left out: the
// tools that run arbitrary code in the server (browser_run_code_unsafe) or read
// files of the pod into a page (browser_file_upload, browser_drop). A new
// version of the server may rename tools, so the version is pinned in the image
// and the smoke test (mise run test:smoke-browser) lists what it serves.
var BrowserToolNames = []string{
	"browser_navigate", "browser_navigate_back", "browser_snapshot", "browser_find",
	"browser_click", "browser_type", "browser_fill_form", "browser_press_key",
	"browser_select_option", "browser_hover", "browser_drag", "browser_wait_for",
	"browser_take_screenshot", "browser_resize", "browser_tabs", "browser_handle_dialog",
	"browser_console_messages", "browser_network_requests", "browser_network_request",
	"browser_evaluate", "browser_emulate_media", "browser_close",
}

// browserStartTimeout bounds the server's start: node loading the bundle on a
// cold pod takes seconds; Chromium itself starts on the first tool call.
const browserStartTimeout = 60 * time.Second

// browserListening matches the line the server prints once it listens.
var browserListening = regexp.MustCompile(`Listening on (http://127\.0\.0\.1:\d+)`)

// BrowserSpec is how a session's browser is started.
type BrowserSpec struct {
	// Bin is the frankie-browser executable of the image; it holds what depends
	// on the image (Chromium, no sandbox, headless, a private profile).
	Bin string
	// Dir is the server's working directory and output directory.
	Dir string
	// Images lets screenshots reach the model as images; unset they are only
	// saved to files, which a text-only model needs.
	Images bool
	// Environ is the runner's environment, for the egress proxy.
	Environ []string
	// Secrets are a Verify session's credentials by name (D284). The server
	// reads them from a file StartBrowser writes: the model types a secret by
	// its name, the server substitutes the value and redacts it in what it returns.
	Secrets map[string]string
	// SecretsFile is that file; StartBrowser sets it.
	SecretsFile string
}

// BrowserArgs are the arguments the runner gives frankie-browser: a loopback
// port of its choice, the evidence directory, whether the model gets images,
// and the pod's egress proxy, which Chromium does not read from the environment.
func BrowserArgs(s BrowserSpec) []string {
	args := []string{
		"--host", "127.0.0.1", "--port", "0",
		"--output-dir", s.Dir,
		"--image-responses", map[bool]string{true: "allow", false: "omit"}[s.Images],
	}
	if s.SecretsFile != "" {
		args = append(args, "--secrets", s.SecretsFile)
	}
	env := environMap(s.Environ)
	if proxy := cmp.Or(env["HTTPS_PROXY"], env["https_proxy"], env["HTTP_PROXY"], env["http_proxy"]); proxy != "" {
		args = append(args, "--proxy-server", proxy)
		if bypass := ProxyBypass(cmp.Or(env["NO_PROXY"], env["no_proxy"])); bypass != "" {
			args = append(args, "--proxy-bypass", bypass)
		}
	}
	return args
}

// ProxyBypass turns a NO_PROXY list into Chromium's bypass list: a leading dot
// (.svc) matches the domain's hosts there and becomes a wildcard.
func ProxyBypass(noProxy string) string {
	var out []string
	for _, h := range strings.Split(noProxy, ",") {
		h = strings.TrimSpace(h)
		switch {
		case h == "":
		case strings.HasPrefix(h, "."):
			out = append(out, "*"+h)
		default:
			out = append(out, h)
		}
	}
	return strings.Join(out, ",")
}

func environMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

// listenWatcher is the browser server's output (it prints the line to stdout or
// stderr depending on its version): it keeps the tail for an error and reports
// the address once the server says it listens.
type listenWatcher struct {
	tail *TailBuffer
	addr chan string

	mu      sync.Mutex
	pending []byte
	found   bool
}

func (w *listenWatcher) Write(p []byte) (int, error) {
	_, _ = w.tail.Write(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.found {
		w.pending = append(w.pending, p...)
		if m := browserListening.FindSubmatch(w.pending); m != nil {
			w.found, w.pending = true, nil
			w.addr <- string(m[1])
		} else if len(w.pending) > 8<<10 {
			w.pending = w.pending[len(w.pending)-1<<10:]
		}
	}
	return len(p), nil
}

// StartBrowser starts the browser server and returns it as the harness sees
// it, with the function that stops it. The server outlives the Start RPC that
// asked for it, so it is not tied to that call's context. Its arguments may
// hold the egress proxy's credential: they are never logged.
func StartBrowser(s BrowserSpec) (MCPServer, func(), error) {
	if s.Bin == "" {
		return MCPServer{}, nil, errors.New("this image carries no browser (the runner has no --browser-bin); use the verifier image")
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return MCPServer{}, nil, fmt.Errorf("evidence directory: %w", err)
	}
	cleanup := func() {}
	if len(s.Secrets) > 0 {
		// Outside the evidence directory, readable by the runner's user only.
		dir, err := os.MkdirTemp("", "frankie-browser-secrets-")
		if err != nil {
			return MCPServer{}, nil, fmt.Errorf("secrets directory: %w", err)
		}
		cleanup = func() { _ = os.RemoveAll(dir) }
		body, err := DotenvSecrets(s.Secrets)
		if err == nil {
			s.SecretsFile = filepath.Join(dir, "secrets.env")
			err = os.WriteFile(s.SecretsFile, body, 0o600)
		}
		if err != nil {
			cleanup()
			return MCPServer{}, nil, fmt.Errorf("secrets file: %w", err)
		}
	}
	// Not tied to a context: the session outlives the RPC that started it.
	cmd := exec.CommandContext(context.Background(), s.Bin, BrowserArgs(s)...)
	cmd.Dir = s.Dir
	cmd.Env = s.Environ
	SetProcessGroup(cmd)
	out := &listenWatcher{tail: NewTailBuffer(4 << 10), addr: make(chan string, 1)}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		cleanup()
		return MCPServer{}, nil, fmt.Errorf("start %s: %w", s.Bin, err)
	}
	var once sync.Once
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	stop := func() {
		once.Do(func() {
			defer cleanup()
			TerminateGroup(cmd)
			select {
			case <-exited:
			case <-time.After(3 * time.Second):
				KillGroup(cmd)
				<-exited
			}
		})
	}

	timer := time.NewTimer(browserStartTimeout)
	defer timer.Stop()
	select {
	case a := <-out.addr:
		return MCPServer{Name: BrowserServerName, URL: a + browserPath, Tools: BrowserToolNames}, stop, nil
	case <-exited:
		cleanup()
		return MCPServer{}, nil, fmt.Errorf("the browser server exited at start: %s", strings.TrimSpace(out.tail.String()))
	case <-timer.C:
		stop()
		return MCPServer{}, nil, fmt.Errorf("the browser server did not start within %s: %s", browserStartTimeout, strings.TrimSpace(out.tail.String()))
	}
}

// DotenvSecrets renders credentials as a dotenv file, names sorted, each value
// in a quote its text does not contain. A value with all three quotes or a
// newline cannot be written safely and is refused (the value is never in the error).
func DotenvSecrets(secrets map[string]string) ([]byte, error) {
	names := make([]string, 0, len(secrets))
	for n := range secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, n := range names {
		v := secrets[n]
		q := ""
		for _, c := range []string{"'", `"`, "`"} {
			if !strings.Contains(v, c) {
				q = c
				break
			}
		}
		if q == "" || strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("credential %s cannot be written to a secrets file", n)
		}
		b.WriteString(n + "=" + q + v + q + "\n")
	}
	return b.Bytes(), nil
}
