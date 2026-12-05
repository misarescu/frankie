package runner

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
)

// MaxReadFileBytes is the largest file ReadFile streams (M20, D249): evidence
// is a screenshot, a response body or a log, and the control plane keeps it.
const MaxReadFileBytes = 10 << 20

// readFileChunk is the size of one message of a ReadFile stream.
const readFileChunk = 256 << 10

// ReadFile streams a file of the pod to the control plane (M20, D249). The
// control plane keeps what a Verify session records as evidence, since the pod
// has no credential for the object store and is deleted after the session.
//
// The path must name a regular file that, once its symbolic links are resolved,
// is under the evidence directory (a relative path is taken from it) or the
// workspace: the agent controls the pod's files, so a link it makes cannot
// lead the runner to read anything else, such as the runner's own environment
// or another process's files. A file larger than MaxReadFileBytes is refused.
func (s *Server) ReadFile(req *runnerv1.ReadFileRequest, stream runnerv1.RunnerService_ReadFileServer) error {
	path, err := s.readablePath(req.GetPath())
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return status.Errorf(codes.NotFound, "open %s: %v", req.GetPath(), err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	switch {
	case err != nil:
		return status.Errorf(codes.Internal, "stat %s: %v", req.GetPath(), err)
	case !info.Mode().IsRegular():
		return status.Errorf(codes.InvalidArgument, "%s is not a regular file", req.GetPath())
	case info.Size() > MaxReadFileBytes:
		return status.Errorf(codes.ResourceExhausted, "%s is %d bytes, at most %d", req.GetPath(), info.Size(), MaxReadFileBytes)
	}
	// The file may grow while it is read: the limit holds for what is sent.
	r := io.LimitReader(f, MaxReadFileBytes+1)
	buf := make([]byte, readFileChunk)
	sent := 0
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if sent += n; sent > MaxReadFileBytes {
				return status.Errorf(codes.ResourceExhausted, "%s grew beyond %d bytes", req.GetPath(), MaxReadFileBytes)
			}
			if sendErr := stream.Send(&runnerv1.ReadFileResponse{Data: buf[:n]}); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return status.Errorf(codes.Internal, "read %s: %v", req.GetPath(), err)
		}
	}
}

// readablePath resolves a requested path to the real file ReadFile may read.
func (s *Server) readablePath(requested string) (string, error) {
	if strings.TrimSpace(requested) == "" || strings.ContainsRune(requested, 0) {
		return "", status.Error(codes.InvalidArgument, "a path is required")
	}
	p := requested
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.evidenceDir, p)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", status.Errorf(codes.NotFound, "%s does not exist", requested)
	}
	for _, root := range []string{s.evidenceDir, s.workdir} {
		if realRoot, err := filepath.EvalSymlinks(root); err == nil && within(realRoot, real) {
			return real, nil
		}
	}
	return "", status.Errorf(codes.PermissionDenied, "%s is outside the evidence directory %s and the workspace", requested, s.evidenceDir)
}

// within reports whether path is root or below it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
