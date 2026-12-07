package runner

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestBrowserArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec BrowserSpec
		want []string
	}{
		{
			name: "no proxy, text-only model",
			spec: BrowserSpec{Dir: "/tmp/e"},
			want: []string{"--host", "127.0.0.1", "--port", "0", "--output-dir", "/tmp/e", "--image-responses", "omit"},
		},
		{
			name: "images for a model that reads them",
			spec: BrowserSpec{Dir: "/tmp/e", Images: true},
			want: []string{"--host", "127.0.0.1", "--port", "0", "--output-dir", "/tmp/e", "--image-responses", "allow"},
		},
		{
			// Chromium reads no proxy variable, so the pod's egress proxy is
			// passed on, and the cluster names it reaches directly with it.
			name: "the pod's egress proxy",
			spec: BrowserSpec{Dir: "/tmp/e", Environ: []string{
				"HTTPS_PROXY=http://x:tok@egress.frankie.svc:3128", "NO_PROXY=localhost,127.0.0.1,.svc,.cluster.local,10.0.0.1", "HOME=/home/agent"}},
			want: []string{"--host", "127.0.0.1", "--port", "0", "--output-dir", "/tmp/e", "--image-responses", "omit",
				"--proxy-server", "http://x:tok@egress.frankie.svc:3128", "--proxy-bypass", "localhost,127.0.0.1,*.svc,*.cluster.local,10.0.0.1"},
		},
		{
			name: "lower-case variables",
			spec: BrowserSpec{Dir: "/tmp/e", Environ: []string{"http_proxy=http://p:3128"}},
			want: []string{"--host", "127.0.0.1", "--port", "0", "--output-dir", "/tmp/e", "--image-responses", "omit", "--proxy-server", "http://p:3128"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BrowserArgs(tc.spec); !slices.Equal(got, tc.want) {
				t.Errorf("BrowserArgs = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProxyBypass(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"localhost, 127.0.0.1":   "localhost,127.0.0.1",
		".svc,.cluster.local":    "*.svc,*.cluster.local",
		"a.example.com,,.b.test": "a.example.com,*.b.test",
	} {
		if got := ProxyBypass(in); got != want {
			t.Errorf("ProxyBypass(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeBrowser is a frankie-browser that prints the line the real one prints and
// then serves nothing. It records its arguments and working directory.
func fakeBrowser(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "frankie-browser")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// M20, D248: the runner starts the browser server, learns the port it chose,
// and offers it as the playwright server; stopping it ends the process group.
func TestStartBrowser(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	bin := fakeBrowser(t, `echo "$@" > `+rec+`; pwd >> `+rec+`
echo "Listening on http://127.0.0.1:41234"
echo 'Put this in your client config:'
exec sleep 600
`)
	server, stop, err := StartBrowser(BrowserSpec{Bin: bin, Dir: dir, Environ: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	if server.Name != "playwright" || server.URL != "http://127.0.0.1:41234/mcp" || !slices.Equal(server.Tools, BrowserToolNames) {
		t.Errorf("server = %+v", server)
	}
	got, _ := os.ReadFile(rec)
	if !strings.Contains(string(got), "--output-dir "+dir) || !strings.HasSuffix(strings.TrimSpace(string(got)), filepath.Base(dir)) {
		t.Errorf("the browser was started as %q", got)
	}
	stop()
	stop() // idempotent
}

func TestStartBrowserFailures(t *testing.T) {
	if _, _, err := StartBrowser(BrowserSpec{Dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "no browser") {
		t.Errorf("no binary: err = %v", err)
	}
	if _, _, err := StartBrowser(BrowserSpec{Bin: "/nonexistent/frankie-browser", Dir: t.TempDir()}); err == nil {
		t.Error("a missing binary started")
	}
	bin := fakeBrowser(t, "echo 'chromium is missing' >&2\nexit 3\n")
	_, _, err := StartBrowser(BrowserSpec{Bin: bin, Dir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "chromium is missing") {
		t.Errorf("a browser that exits at start: err = %v", err)
	}
}

// The tool list the harnesses are given has no tool that runs arbitrary code in
// the server or reads the pod's files into a page.
func TestBrowserToolNamesLeaveOutTheUnsafeOnes(t *testing.T) {
	for _, unsafe := range []string{"browser_run_code_unsafe", "browser_file_upload", "browser_drop"} {
		if slices.Contains(BrowserToolNames, unsafe) {
			t.Errorf("%s is offered", unsafe)
		}
	}
	for _, need := range []string{"browser_navigate", "browser_snapshot", "browser_take_screenshot", "browser_click", "browser_type"} {
		if !slices.Contains(BrowserToolNames, need) {
			t.Errorf("%s is not offered", need)
		}
	}
}

// mcpClient is the smallest streamable-HTTP MCP client that drives the
// browser server: JSON-RPC over POST, the reply as JSON or as one SSE event.
type mcpClient struct {
	t       *testing.T
	url     string
	session string
	id      int
}

func (c *mcpClient) call(method string, params any, notify bool) json.RawMessage {
	c.t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if !notify {
		c.id++
		body["id"] = c.id
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(c.t.Context(), http.MethodPost, c.url, bytes.NewReader(raw))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		c.session = s
	}
	out, _ := io.ReadAll(resp.Body)
	if notify {
		return nil
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			out = []byte(data)
		}
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out, &r); err != nil || r.Error != nil {
		c.t.Fatalf("%s: %s (%v)", method, out, err)
	}
	return r.Result
}

// tool calls a tool and returns the text of its result and the kinds of content parts.
func (c *mcpClient) tool(name string, args map[string]any) (text string, kinds []string) {
	c.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	var r struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(c.call("tools/call", map[string]any{"name": name, "arguments": args}, false), &r); err != nil {
		c.t.Fatal(err)
	}
	for _, p := range r.Content {
		text += p.Text
		kinds = append(kinds, p.Type)
	}
	if r.IsError {
		c.t.Fatalf("%s failed: %s", name, text)
	}
	return text, kinds
}

// The real browser of the verifier image (FRANKIE_BROWSER_BIN; CI runs this
// inside the image, mise run test:smoke-browser does it locally): the runner
// starts it, a client reads a page as text, types into it and saves a
// screenshot as a file, and stopping it ends its processes (M20, D248).
func TestStartBrowserSmoke(t *testing.T) {
	bin := os.Getenv("FRANKIE_BROWSER_BIN")
	if bin == "" {
		t.Skip("FRANKIE_BROWSER_BIN not set (the verifier image has frankie-browser)")
	}
	const secretValue = "s3cr3t-value"
	var gotMu sync.Mutex
	var gotPW string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/got" {
			gotMu.Lock()
			gotPW = r.URL.Query().Get("pw")
			gotMu.Unlock()
			return
		}
		_, _ = io.WriteString(w, `<!doctype html><title>Todo Demo</title><h1>Todo Demo</h1>
<form id=f><label>New item <input name=item></label><label>Secret field <input name=pw></label><button>Add</button></form><ul id=l></ul>
<script>f.onsubmit=e=>{e.preventDefault();const li=document.createElement('li');li.textContent=f.item.value;li.dataset.pw=f.pw.value;document.title=f.pw.value;l.append(li);fetch('/got?pw='+encodeURIComponent(f.pw.value))}</script>`)
	}))
	t.Cleanup(site.Close)
	dir := t.TempDir()
	server, stop, err := StartBrowser(BrowserSpec{Bin: bin, Dir: dir, Environ: os.Environ(), Secrets: map[string]string{"SECRET_PW": secretValue}})
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stop()
		}
	})
	c := &mcpClient{t: t, url: server.URL}
	c.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "smoke", "version": "0"}}, false)
	c.call("notifications/initialized", map[string]any{}, true)

	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(c.call("tools/list", map[string]any{}, false), &listed); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	for _, want := range BrowserToolNames {
		if !slices.Contains(names, want) {
			t.Errorf("the server does not serve %s (serves %v): the pinned version renamed a tool", want, names)
		}
	}

	if text, _ := c.tool("browser_navigate", map[string]any{"url": site.URL}); !strings.Contains(text, "Todo Demo") {
		t.Errorf("navigate = %s", text)
	}
	snapshot, _ := c.tool("browser_snapshot", nil)
	ref := regexp.MustCompile(`textbox "New item" \[ref=(e\d+)\]`).FindStringSubmatch(snapshot)
	if !strings.Contains(snapshot, `heading "Todo Demo"`) || ref == nil {
		t.Fatalf("the page is not readable as text: %s", snapshot)
	}
	// frk-15: a credential is typed by its name; the page gets the value and
	// nothing the session returns, or the evidence directory, holds it.
	var returned strings.Builder
	returned.WriteString(snapshot)
	pwRef := regexp.MustCompile(`textbox "Secret field" \[ref=(e\d+)\]`).FindStringSubmatch(snapshot)
	if pwRef == nil {
		t.Fatalf("no secret field in the snapshot: %s", snapshot)
	}
	typed, _ := c.tool("browser_type", map[string]any{"target": pwRef[1], "text": "SECRET_PW"})
	returned.WriteString(typed)
	c.tool("browser_type", map[string]any{"target": ref[1], "text": "buy milk", "submit": true})
	after, _ := c.tool("browser_snapshot", nil)
	returned.WriteString(after)
	gotMu.Lock()
	if gotPW != secretValue {
		t.Errorf("the page received %q, want the credential's value", gotPW)
	}
	gotMu.Unlock()
	c.tool("browser_take_screenshot", map[string]any{"filename": "secret.png"})
	if strings.Contains(returned.String(), secretValue) {
		t.Error("a tool response holds the credential")
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if b, err := os.ReadFile(p); err == nil && !d.IsDir() && bytes.Contains(b, []byte(secretValue)) && !strings.HasSuffix(p, ".png") {
			t.Errorf("%s holds the credential", p)
		}
		return nil
	})
	if !strings.Contains(after, "buy milk") {
		t.Errorf("the typed item is not on the page: %s", after)
	}
	// The screenshot is a file in the evidence directory, and the reply holds
	// no image for a text-only model.
	if _, kinds := c.tool("browser_take_screenshot", map[string]any{"filename": "shot.png"}); slices.Contains(kinds, "image") {
		t.Errorf("a screenshot came back as an image: %v", kinds)
	}
	png, err := os.ReadFile(filepath.Join(dir, "shot.png"))
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Errorf("shot.png = %d bytes, %v", len(png), err)
	}

	stop()
	stopped = true
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Error("the browser server still answers after stop")
	}
}

// frk-15: the session's credentials reach the browser server as a dotenv file of
// its own, readable by the runner only and outside the evidence directory, and
// the file goes with the server.
func TestStartBrowserSecretsFile(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	bin := fakeBrowser(t, `echo "$@" > `+rec+`
while [ "$1" != "--secrets" ]; do shift; done
cp "$2" `+rec+`.env; stat -c %a "$2" >> `+rec+`.env; echo "$2" >> `+rec+`.env
echo "Listening on http://127.0.0.1:41234"
exec sleep 600
`)
	_, stop, err := StartBrowser(BrowserSpec{Bin: bin, Dir: dir, Environ: os.Environ(), Secrets: map[string]string{"B_PW": "p'w", "A_USER": "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(rec + ".env")
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if len(lines) != 4 || lines[0] != "A_USER='alice'" || lines[1] != `B_PW="p'w"` || lines[2] != "600" {
		t.Fatalf("secrets file = %q", got)
	}
	path := lines[3]
	if strings.HasPrefix(path, dir) {
		t.Errorf("the secrets file %s is in the evidence directory", path)
	}
	stop()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the secrets file outlives the server: %v", err)
	}
	if _, err := DotenvSecrets(map[string]string{"X": "a'b\"c`d"}); err == nil {
		t.Error("a value with every quote was written")
	}
}
