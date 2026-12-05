package activities

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/runner"
	"github.com/misarescu/frankie/internal/runner/askhuman"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// The tools of the verify server (M20, D249): record_evidence keeps a file of
// the session's pod in the object store, and open_findings lists what earlier
// runs already filed for the target. The runner relays each call as a
// factory_call event, like the factory-driver's (D211); the control plane
// answers here, where the object store, the database and the issue tracker are.

// maxEvidencePerRun bounds the files one Verify run keeps.
const maxEvidencePerRun = 100

// verifyRun loads the Verify run a session belongs to.
func (a *Activities) verifyRun(ctx context.Context, run StartRunResult) (store.VerifyRun, error) {
	id, err := uuid.Parse(run.VerifyRunID)
	if err != nil {
		return store.VerifyRun{}, fmt.Errorf("verify run id %q: %w", run.VerifyRunID, err)
	}
	return a.Store.GetVerifyRun(ctx, id)
}

// isVerifyTool reports whether tool is one of the verify server's.
func isVerifyTool(tool string) bool {
	return tool == askhuman.ToolRecordEvidence || tool == askhuman.ToolOpenFindings
}

// runVerifyTool runs one tool of the verify server for the session's Verify
// run and returns the result as JSON text, or the reason it failed, written for
// the agent to read.
func (a *Activities) runVerifyTool(ctx context.Context, run StartRunResult, rc runnerv1.RunnerServiceClient, ev factoryCallEvent) (string, error) {
	if run.VerifyRunID == "" {
		return "", errors.New("the verify tools are for a Verify run's session")
	}
	vr, err := a.verifyRun(ctx, run)
	if err != nil {
		a.Log.Warn("verify run of a verify tool call", "step", run.StepRunID, "error", err)
		return "", errors.New("the session's Verify run could not be read; try again")
	}
	switch ev.Tool {
	case askhuman.ToolRecordEvidence:
		return a.recordEvidence(ctx, vr, rc, ev)
	case askhuman.ToolOpenFindings:
		return a.openFindings(ctx, vr)
	}
	return "", fmt.Errorf("unknown verify tool %q", ev.Tool)
}

// evidenceID is the id of the evidence one call of record_evidence makes: a
// function of the run and the call, so a call the control plane handles twice (a
// retried session activity resuming its event stream) keeps one file.
func evidenceID(verifyRunID uuid.UUID, requestID string) uuid.UUID {
	return uuid.NewSHA1(verifyRunID, []byte("evidence/"+requestID))
}

// recordEvidence reads the file from the session's pod, keeps it in the object
// store under verify/<run>/<evidence id>.<ext> and records it.
func (a *Activities) recordEvidence(ctx context.Context, vr store.VerifyRun, rc runnerv1.RunnerServiceClient, ev factoryCallEvent) (string, error) {
	if a.Objects == nil {
		return "", errors.New("evidence is not kept in this deployment (no object store is configured): describe what you saw in the finding's actual result instead")
	}
	var args struct{ Path, Kind, Caption string }
	if err := json.Unmarshal(ev.Arguments, &args); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	kind := domain.EvidenceKind(cmp.Or(args.Kind, string(domain.EvidenceOther)))
	if !kind.Valid() {
		return "", fmt.Errorf("kind must be one of %s, not %q", strings.Join(askhuman.EvidenceKinds, ", "), args.Kind)
	}
	id := evidenceID(vr.ID, ev.RequestID)
	if have, err := a.Store.GetVerifyEvidence(ctx, id); err == nil {
		return evidenceResult(have), nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", errors.New("the evidence could not be recorded; try again")
	}
	all, err := a.Store.ListVerifyEvidence(ctx, vr.ID)
	if err != nil {
		return "", errors.New("the evidence could not be recorded; try again")
	}
	if len(all) >= maxEvidencePerRun {
		return "", fmt.Errorf("this run already keeps %d files of evidence, the most it keeps: report with what you have", maxEvidencePerRun)
	}

	data, err := readRunnerFile(ctx, rc, args.Path)
	if err != nil {
		return "", err
	}
	contentType, ext := evidenceType(data)
	if !strings.HasPrefix(contentType, "image/") {
		// A screenshot cannot be searched, but a response or a log can: refuse
		// the one that shows a credential the session holds.
		leaks, err := a.leaksCredential(ctx, vr, data)
		if err != nil {
			a.Log.Warn("check evidence for credentials", "verify_run", vr.ID, "error", err)
			return "", errors.New("the file could not be checked for credentials; try again")
		}
		if leaks {
			return "", errors.New("the file shows the value of a credential and is not kept: remove it from the file and record it again")
		}
	}
	key := fmt.Sprintf("verify/%s/%s.%s", vr.ID, id, ext)
	if err := a.Objects.Put(ctx, key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
		a.Log.Warn("store evidence", "verify_run", vr.ID, "error", err)
		return "", errors.New("the evidence could not be stored; try again")
	}
	have, err := a.Store.AddVerifyEvidence(ctx, store.NewVerifyEvidence{ID: id, VerifyRunID: vr.ID, ObjectKey: key, Kind: kind,
		ContentType: contentType, SizeBytes: int64(len(data)), Caption: strings.TrimSpace(args.Caption)})
	if err != nil {
		a.Log.Warn("record evidence", "verify_run", vr.ID, "error", err)
		return "", errors.New("the evidence could not be recorded; try again")
	}
	return evidenceResult(have), nil
}

func evidenceResult(e store.VerifyEvidence) string {
	b, _ := json.Marshal(map[string]any{"evidence_id": e.ID.String(), "kind": e.Kind, "size": e.SizeBytes})
	return string(b)
}

// evidenceType is the content type and file extension a file of evidence is
// kept with. It is read from the bytes, not taken from the agent or the file's
// name: only images that a browser draws as images are kept as such, and every
// other text is kept as plain text, so evidence a page or an agent made cannot
// run as a page when someone opens it.
func evidenceType(data []byte) (contentType, ext string) {
	switch ct := http.DetectContentType(data); ct {
	case "image/png":
		return ct, "png"
	case "image/jpeg":
		return ct, "jpg"
	case "image/gif":
		return ct, "gif"
	case "image/webp":
		return ct, "webp"
	}
	head := data[:min(len(data), 8192)]
	if utf8.Valid(data) && !bytes.Contains(head, []byte{0}) {
		return "text/plain; charset=utf-8", "txt"
	}
	return "application/octet-stream", "bin"
}

// readRunnerFile reads a file of the session's pod through the runner,
// refusing what the runner does and more than it may send.
func readRunnerFile(ctx context.Context, rc runnerv1.RunnerServiceClient, path string) ([]byte, error) {
	stream, err := rc.ReadFile(ctx, &runnerv1.ReadFileRequest{Path: path})
	if err != nil {
		return nil, readFileError(path, err)
	}
	var buf bytes.Buffer
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return buf.Bytes(), nil
		}
		if err != nil {
			return nil, readFileError(path, err)
		}
		if buf.Len()+len(resp.GetData()) > runner.MaxReadFileBytes {
			return nil, fmt.Errorf("%s is larger than %d MiB", path, runner.MaxReadFileBytes>>20)
		}
		buf.Write(resp.GetData())
	}
}

// readFileError words a failed read for the agent.
func readFileError(path string, err error) error {
	st := status.Convert(err)
	switch st.Code() {
	case codes.NotFound:
		return fmt.Errorf("%s does not exist in the sandbox: save the file first (a bare file name is looked up in %s)", path, runner.EvidenceDir)
	case codes.PermissionDenied, codes.InvalidArgument, codes.ResourceExhausted:
		return fmt.Errorf("%s cannot be recorded: %s", path, st.Message())
	}
	return fmt.Errorf("%s could not be read from the sandbox; try again", path)
}

// leaksCredential reports whether data holds the value of a credential of the
// run's target. Values shorter than four bytes are not searched for: they would
// match anything.
func (a *Activities) leaksCredential(ctx context.Context, vr store.VerifyRun, data []byte) (bool, error) {
	env, err := a.verifyCredentials(ctx, vr.ProjectID, vr.Target)
	if err != nil {
		return false, err
	}
	for _, v := range env {
		if len(v) >= 4 && bytes.Contains(data, []byte(v)) {
			return true, nil
		}
	}
	return false, nil
}

// knownFinding is an open problem an earlier Verify run filed, as open_findings
// shows it to the agent.
type knownFinding struct {
	Fingerprint string `json:"fingerprint"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	IssueKey    string `json:"issue_key,omitempty"`
}

// openFindings lists the open verify-found issues of the run's target.
func (a *Activities) openFindings(ctx context.Context, vr store.VerifyRun) (string, error) {
	open, err := a.openVerifyIssues(ctx, vr.ProjectID)
	if err != nil {
		a.Log.Warn("list open verify findings", "verify_run", vr.ID, "error", err)
		return "", errors.New("the open findings could not be read from the issue tracker; try again")
	}
	known := []knownFinding{}
	for _, is := range open {
		fp, target, ok := verifyMarkerOf(is.Body)
		if !ok || target != vr.Target {
			continue
		}
		known = append(known, knownFinding{Fingerprint: fp, Title: is.Title, URL: cmp.Or(is.URL, is.Ref), IssueKey: issueKey(is)})
	}
	b, err := json.Marshal(known)
	return string(b), err
}

// openVerifyIssues lists the open issues of the project's tracker that Verify
// runs filed.
func (a *Activities) openVerifyIssues(ctx context.Context, projectID uuid.UUID) ([]domain.ExternalIssue, error) {
	if a.Trackers == nil {
		return nil, errors.New("no issue tracker")
	}
	tr, err := a.Trackers.ForProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return tr.List(ctx, tracker.Query{Label: domain.VerifyLabel})
}

// issueKey is how a person names an issue: its tracker's key, else its number.
func issueKey(is domain.ExternalIssue) string {
	if is.Key != "" {
		return is.Key
	}
	if is.Number > 0 {
		return fmt.Sprintf("#%d", is.Number)
	}
	return ""
}
