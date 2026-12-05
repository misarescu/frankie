package activities

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// evidenceRunner is a runner whose pod holds some files: it serves them to
// ReadFile in small chunks, as the real one does in large ones, and refuses
// what the real one does.
type evidenceRunner struct {
	runnerv1.UnimplementedRunnerServiceServer
	mu      sync.Mutex
	files   map[string][]byte
	reads   []string
	replies []*runnerv1.ToolResultRequest
}

func (r *evidenceRunner) ReadFile(req *runnerv1.ReadFileRequest, s grpc.ServerStreamingServer[runnerv1.ReadFileResponse]) error {
	r.mu.Lock()
	r.reads = append(r.reads, req.GetPath())
	b, ok := r.files[req.GetPath()]
	r.mu.Unlock()
	switch {
	case strings.HasPrefix(req.GetPath(), "/etc/"):
		return status.Error(codes.PermissionDenied, "outside the evidence directory and the workspace")
	case !ok:
		return status.Error(codes.NotFound, "no such file")
	case len(b) > runner.MaxReadFileBytes:
		return status.Error(codes.ResourceExhausted, "larger than 10 MiB")
	}
	for len(b) > 0 {
		n := min(len(b), 7)
		if err := s.Send(&runnerv1.ReadFileResponse{Data: b[:n]}); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

func (r *evidenceRunner) ToolResult(_ context.Context, req *runnerv1.ToolResultRequest) (*runnerv1.ToolResultResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies = append(r.replies, req)
	return &runnerv1.ToolResultResponse{}, nil
}

func serveRunner(t *testing.T, srv runnerv1.RunnerServiceServer) runnerv1.RunnerServiceClient {
	t.Helper()
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := grpc.NewServer()
	runnerv1.RegisterRunnerServiceServer(g, srv)
	go func() { _ = g.Serve(lis) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return runnerv1.NewRunnerServiceClient(conn)
}

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1, 2, 3}, 40)...)

// toolFx is a prepared Verify run with a runner holding files and an object
// store on disk.
type toolFx struct {
	*verifyFx
	vr      store.VerifyRun
	run     StartRunResult
	runner  *evidenceRunner
	client  runnerv1.RunnerServiceClient
	objects objectstore.Store
}

func newToolFx(t *testing.T) *toolFx {
	t.Helper()
	f := newVerifyFx(t, nil)
	objects, err := objectstore.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.a.Objects = objects
	vr := f.newRun(t, "staging")
	s, err := f.prepare(f.input(vr), f.a)
	if err != nil {
		t.Fatal(err)
	}
	r := &evidenceRunner{files: map[string][]byte{}}
	return &toolFx{verifyFx: f, vr: vr, run: s.Run, runner: r, client: serveRunner(t, r), objects: objects}
}

func (f *toolFx) call(t *testing.T, id, tool, args string) (string, error) {
	t.Helper()
	return f.a.runFactoryTool(t.Context(), IssueRunInput{}, f.run, f.client, factoryCallEvent{RequestID: id, Tool: tool, Arguments: json.RawMessage(args)})
}

func (f *toolFx) record(t *testing.T, id, args string) (string, error) {
	t.Helper()
	return f.call(t, id, "record_evidence", args)
}

// evidenceOf decodes a record_evidence result.
func evidenceOf(t *testing.T, result string) (id uuid.UUID) {
	t.Helper()
	var r struct {
		EvidenceID uuid.UUID `json:"evidence_id"`
		Kind       string    `json:"kind"`
		Size       int64     `json:"size"`
	}
	if err := json.Unmarshal([]byte(result), &r); err != nil || r.EvidenceID == uuid.Nil {
		t.Fatalf("result = %q, %v", result, err)
	}
	return r.EvidenceID
}

// M20, D249: record_evidence reads the file from the session's pod, keeps it in
// the object store and records it, and returns its id. The same call, handled
// twice (a retried activity resuming its stream), keeps one file.
func TestRecordEvidence(t *testing.T) {
	f := newToolFx(t)
	f.runner.files["/tmp/frankie-evidence/cover.png"] = pngBytes
	args := `{"path":"/tmp/frankie-evidence/cover.png","kind":"screenshot","caption":"The cover overlaps the title"}`
	res, err := f.record(t, "c1", args)
	if err != nil {
		t.Fatal(err)
	}
	id := evidenceOf(t, res)
	e, err := f.st.GetVerifyEvidence(t.Context(), id)
	if err != nil || e.VerifyRunID != f.vr.ID || e.Kind != domain.EvidenceScreenshot || e.ContentType != "image/png" || e.SizeBytes != int64(len(pngBytes)) ||
		e.Caption != "The cover overlaps the title" || e.ObjectKey != fmt.Sprintf("verify/%s/%s.png", f.vr.ID, id) {
		t.Fatalf("evidence = %+v, %v", e, err)
	}
	rc, _, err := f.objects.Get(t.Context(), e.ObjectKey)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, pngBytes) {
		t.Errorf("the object holds %d bytes, want the file's %d", len(got), len(pngBytes))
	}

	again, err := f.record(t, "c1", args)
	if err != nil || evidenceOf(t, again) != id {
		t.Errorf("the same call again = %q, %v; want evidence %s", again, err, id)
	}
	if all, err := f.st.ListVerifyEvidence(t.Context(), f.vr.ID); err != nil || len(all) != 1 {
		t.Errorf("evidence = %d, %v; want one", len(all), err)
	}
	if other, err := f.record(t, "c2", args); err != nil || evidenceOf(t, other) == id {
		t.Errorf("another call = %q, %v; want its own evidence", other, err)
	}
}

// What is kept is typed by what it is, never by what the agent says: a page
// saved as evidence is kept as plain text, so opening it cannot run it.
func TestRecordEvidenceKindsAndTypes_M20(t *testing.T) {
	f := newToolFx(t)
	f.runner.files["page.html"] = []byte("<html><script>alert(1)</script></html>")
	f.runner.files["body.json"] = []byte(`{"error":"boom"}`)
	f.runner.files["blob.bin"] = []byte{0, 1, 2, 3, 0xff}
	f.runner.files["drawing.svg"] = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	for i, tc := range []struct {
		path, wantType, wantExt string
		kind                    domain.EvidenceKind
	}{
		{"page.html", "text/plain; charset=utf-8", "txt", domain.EvidenceOther},
		{"body.json", "text/plain; charset=utf-8", "txt", domain.EvidenceOther},
		{"blob.bin", "application/octet-stream", "bin", domain.EvidenceOther},
		{"drawing.svg", "text/plain; charset=utf-8", "txt", domain.EvidenceOther},
	} {
		res, err := f.record(t, fmt.Sprint("t", i), fmt.Sprintf(`{"path":%q,"caption":"c"}`, tc.path))
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		e, err := f.st.GetVerifyEvidence(t.Context(), evidenceOf(t, res))
		if err != nil || e.ContentType != tc.wantType || !strings.HasSuffix(e.ObjectKey, "."+tc.wantExt) || e.Kind != tc.kind {
			t.Errorf("%s kept as %+v, %v; want %s", tc.path, e, err, tc.wantType)
		}
	}
}

// Evidence that cannot be kept says why, in words the agent can act on, and
// keeps nothing.
func TestRecordEvidenceRefusals_M20(t *testing.T) {
	f := newToolFx(t)
	f.runner.files["notes.txt"] = []byte("the password is hunter2-s3cret, as typed")
	f.credential(t, "VERIFY_PASSWORD", "hunter2-s3cret")
	f.runner.files["fine.log"] = []byte("GET /books 200")
	for name, tc := range map[string]struct{ args, want string }{
		"a missing file":                   {`{"path":"nothing.png","caption":"c"}`, "does not exist in the sandbox"},
		"a path the runner refuses":        {`{"path":"/etc/shadow","caption":"c"}`, "cannot be recorded: outside the evidence directory"},
		"a kind that is not one":           {`{"path":"fine.log","kind":"video","caption":"c"}`, "kind must be one of"},
		"a file that shows a credential":   {`{"path":"notes.txt","caption":"c"}`, "shows the value of a credential"},
		"arguments that are not an object": {`[1]`, "arguments"},
	} {
		if res, err := f.record(t, "r-"+name, tc.args); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: result %q, err %v; want an error with %q", name, res, err, tc.want)
		}
	}
	if all, err := f.st.ListVerifyEvidence(t.Context(), f.vr.ID); err != nil || len(all) != 0 {
		t.Errorf("evidence = %+v, %v; want none", all, err)
	}

	// A run keeps a bounded number of files.
	for i := range maxEvidencePerRun {
		if _, err := f.a.Store.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{VerifyRunID: f.vr.ID, ObjectKey: fmt.Sprint("verify/x/", i), Kind: domain.EvidenceLog}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.record(t, "one-too-many", `{"path":"fine.log","caption":"c"}`); err == nil || !strings.Contains(err.Error(), "already keeps") {
		t.Errorf("one more file: %v", err)
	}

	// Without an object store nothing is kept, and the agent is told.
	f.a.Objects = nil
	if _, err := f.record(t, "no-store", `{"path":"fine.log","caption":"c"}`); err == nil || !strings.Contains(err.Error(), "not kept in this deployment") {
		t.Errorf("without a store: %v", err)
	}
}

// A file larger than the cap, which a runner that does not check could send,
// is refused here too.
func TestReadRunnerFileCap_M20(t *testing.T) {
	f := newToolFx(t)
	f.runner.files["huge.log"] = bytes.Repeat([]byte("x"), runner.MaxReadFileBytes+1)
	if _, err := f.record(t, "huge", `{"path":"huge.log","caption":"c"}`); err == nil || !strings.Contains(err.Error(), "cannot be recorded") {
		t.Errorf("err = %v", err)
	}
}

func TestEvidenceType_M20(t *testing.T) {
	for name, tc := range map[string]struct {
		data     []byte
		wantType string
		wantExt  string
	}{
		"png":  {pngBytes, "image/png", "png"},
		"jpeg": {append([]byte{0xff, 0xd8, 0xff, 0xe0}, make([]byte, 20)...), "image/jpeg", "jpg"},
		"gif":  {[]byte("GIF89a....."), "image/gif", "gif"},
		"webp": {append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 20)...), "image/webp", "webp"},
		"text": {[]byte("hello"), "text/plain; charset=utf-8", "txt"},
		"html": {[]byte("<!DOCTYPE html><html></html>"), "text/plain; charset=utf-8", "txt"},
		"nul":  {[]byte("a\x00b"), "application/octet-stream", "bin"},
		"utf8": {[]byte("caf\xc3\xa9"), "text/plain; charset=utf-8", "txt"},
		"bad":  {[]byte{0xc3, 0x28}, "application/octet-stream", "bin"},
		"none": {nil, "text/plain; charset=utf-8", "txt"},
	} {
		if ct, ext := evidenceType(tc.data); ct != tc.wantType || ext != tc.wantExt {
			t.Errorf("%s = %s, %s; want %s, %s", name, ct, ext, tc.wantType, tc.wantExt)
		}
	}
}

// open_findings lists the open verify-found issues of the run's target with
// their fingerprints, and only theirs.
func TestOpenFindings_M20(t *testing.T) {
	f := newToolFx(t)
	tr := &fakeIssues{open: []domain.ExternalIssue{
		{Ref: "https://github.com/o/r/issues/4", Number: 4, Title: "Cover overlaps", URL: "https://github.com/o/r/issues/4",
			Body: "text\n" + verifyMarker("cover-overlaps-title", "staging") + "\n"},
		{Ref: "https://github.com/o/r/issues/5", Number: 5, Title: "Another target", Body: verifyMarker("login-fails", "prod")},
		{Ref: "https://github.com/o/r/issues/6", Number: 6, Title: "Not Frankie's", Body: "nothing"},
		{Ref: "jira:1", Key: "FL-9", Title: "On Jira", Body: verifyMarker("search-empty", "staging")},
	}}
	f.a.Trackers = trackertest.Resolver{Tracker: tr}
	res, err := f.call(t, "o1", "open_findings", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var got []knownFinding
	if err := json.Unmarshal([]byte(res), &got); err != nil {
		t.Fatal(err)
	}
	want := []knownFinding{
		{Fingerprint: "cover-overlaps-title", Title: "Cover overlaps", URL: "https://github.com/o/r/issues/4", IssueKey: "#4"},
		{Fingerprint: "search-empty", Title: "On Jira", URL: "jira:1", IssueKey: "FL-9"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("open findings = %+v, want %+v", got, want)
	}
	if tr.listed.Label != domain.VerifyLabel {
		t.Errorf("listed %+v, want the verify-found label", tr.listed)
	}

	// None is an empty list, not null; a tracker that fails is an error to retry.
	tr.open = nil
	if res, err := f.call(t, "o2", "open_findings", `{}`); err != nil || res != "[]" {
		t.Errorf("none = %q, %v", res, err)
	}
	tr.listErr = fmt.Errorf("tracker down")
	if _, err := f.call(t, "o3", "open_findings", `{}`); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Errorf("a failing tracker = %v", err)
	}
}

// The tools of the verify server are for a Verify run's session, and an unknown
// one is refused.
func TestVerifyToolRefusals_M20(t *testing.T) {
	f := newToolFx(t)
	if _, err := f.a.runFactoryTool(t.Context(), IssueRunInput{}, StartRunResult{}, f.client, factoryCallEvent{RequestID: "x", Tool: "record_evidence", Arguments: json.RawMessage(`{}`)}); err == nil ||
		!strings.Contains(err.Error(), "Verify run's session") {
		t.Errorf("a session of no Verify run: %v", err)
	}
	if _, err := f.a.runVerifyTool(t.Context(), f.run, f.client, factoryCallEvent{RequestID: "x", Tool: "nope"}); err == nil {
		t.Error("an unknown tool was run")
	}
	// Any other tool goes to the factory-driver as before.
	f.a.FactoryDriver = &fakeFactory{result: "ok"}
	if res, err := f.call(t, "x", "flag_rollout_status", `{}`); err != nil || res != "ok" {
		t.Errorf("a factory-driver tool = %q, %v", res, err)
	}
}

// A verify call in the session's event stream is answered through the runner
// with its result or its reason, like the factory-driver's (D211).
func TestFactoryCallAnswersVerifyTools_M20(t *testing.T) {
	f := newToolFx(t)
	f.runner.files["a.png"] = pngBytes
	f.a.factoryCall(t.Context(), IssueRunInput{}, f.run, f.client, factoryEvent("v1", "record_evidence", `{"path":"a.png","kind":"screenshot","caption":"shows it"}`))
	f.a.factoryCall(t.Context(), IssueRunInput{}, f.run, f.client, factoryEvent("v2", "record_evidence", `{"path":"gone.png","caption":"c"}`))
	f.runner.mu.Lock()
	defer f.runner.mu.Unlock()
	if len(f.runner.replies) != 2 {
		t.Fatalf("replies = %+v", f.runner.replies)
	}
	if ok := f.runner.replies[0]; ok.GetRequestId() != "v1" || ok.GetError() != "" || !strings.Contains(ok.GetResult(), "evidence_id") {
		t.Errorf("first reply = %+v", ok)
	}
	if bad := f.runner.replies[1]; bad.GetRequestId() != "v2" || bad.GetResult() != "" || !strings.Contains(bad.GetError(), "does not exist") {
		t.Errorf("second reply = %+v", bad)
	}
}
