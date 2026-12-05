package runner

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc/codes"

	runnerv1 "github.com/misarescu/frankie/gen/frankie/runner/v1"
)

// readFileRunner is a runner whose evidence directory and workspace are
// directories of a test.
func readFileRunner(t *testing.T) (c runnerv1.RunnerServiceClient, evidence, workspace, outside string) {
	t.Helper()
	root := t.TempDir()
	evidence, workspace, outside = filepath.Join(root, "evidence"), filepath.Join(root, "repo"), filepath.Join(root, "outside")
	for _, d := range []string{evidence, workspace, outside} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	srv := NewServer(workspace, nil)
	srv.evidenceDir = evidence
	return newTestClient(t, srv), evidence, workspace, outside
}

func readFile(t *testing.T, c runnerv1.RunnerServiceClient, path string) ([]byte, error) {
	t.Helper()
	stream, err := c.ReadFile(t.Context(), &runnerv1.ReadFileRequest{Path: path})
	if err != nil {
		return nil, err
	}
	var out []byte
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, resp.GetData()...)
	}
}

// M20, D249: a Verify session's evidence is read from the evidence directory by
// a path relative to it or an absolute one, and from the workspace.
func TestReadFile(t *testing.T) {
	c, evidence, workspace, _ := readFileRunner(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 3*readFileChunk/16+7) // several messages
	for path, content := range map[string][]byte{
		filepath.Join(evidence, "cover.png"): []byte("png-bytes"),
		filepath.Join(evidence, "big.log"):   big,
		filepath.Join(workspace, "notes.md"): []byte("from the workspace"),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, path string
		want       []byte
	}{
		{"relative to the evidence directory", "cover.png", []byte("png-bytes")},
		{"absolute in the evidence directory", filepath.Join(evidence, "cover.png"), []byte("png-bytes")},
		{"a file of several messages", "big.log", big},
		{"in the workspace", filepath.Join(workspace, "notes.md"), []byte("from the workspace")},
		{"a path that climbs and returns", "../evidence/cover.png", []byte("png-bytes")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readFile(t, c, tc.path)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Errorf("ReadFile(%q) = %d bytes, %v; want %d bytes", tc.path, len(got), err, len(tc.want))
			}
		})
	}
}

// What the agent could point the runner at is refused: files outside the two
// directories, links out of them, and anything that is not a small regular file.
func TestReadFileRefusals_M20(t *testing.T) {
	c, evidence, workspace, outside := readFileRunner(t)
	secret := filepath.Join(outside, "secret")
	for path, content := range map[string][]byte{
		secret:                             []byte("do not read"),
		filepath.Join(evidence, "huge"):    bytes.Repeat([]byte{'x'}, MaxReadFileBytes+1),
		filepath.Join(evidence, "exactly"): bytes.Repeat([]byte{'x'}, MaxReadFileBytes),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(evidence, "link-file"):  secret,
		filepath.Join(evidence, "link-dir"):   outside,
		filepath.Join(workspace, "link-file"): secret,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(evidence, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		want       codes.Code
	}{
		{"outside both directories", secret, codes.PermissionDenied},
		{"climbing out", "../outside/secret", codes.PermissionDenied},
		{"a link to a file outside", "link-file", codes.PermissionDenied},
		{"a link through a directory outside", "link-dir/secret", codes.PermissionDenied},
		{"a link in the workspace", filepath.Join(workspace, "link-file"), codes.PermissionDenied},
		{"a system file", "/etc/passwd", codes.PermissionDenied},
		{"a directory", "dir", codes.InvalidArgument},
		{"a file over the limit", "huge", codes.ResourceExhausted},
		{"a missing file", "nothing.png", codes.NotFound},
		{"no path", "", codes.InvalidArgument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readFile(t, c, tc.path)
			if err == nil {
				t.Fatalf("ReadFile(%q) = %d bytes, want an error", tc.path, len(got))
			}
			wantCode(t, err, tc.want)
		})
	}
	// A file of exactly the limit is read.
	if got, err := readFile(t, c, "exactly"); err != nil || len(got) != MaxReadFileBytes {
		t.Errorf("ReadFile of a file at the limit = %d bytes, %v", len(got), err)
	}
}
