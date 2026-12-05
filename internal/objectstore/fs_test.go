package objectstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newFS(t *testing.T) (*FS, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "objects")
	s, err := NewFS(root)
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func readAll(t *testing.T, s Store, key string) ([]byte, Info) {
	t.Helper()
	rc, info, err := s.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return b, info
}

// M20, D216: put, get, stat, overwrite and delete on the filesystem store.
func TestFSRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, root := newFS(t)
	data := []byte("\x89PNG not really")
	if err := s.Put(ctx, "verify/run-1/shot.png", bytes.NewReader(data), int64(len(data)), "image/png"); err != nil {
		t.Fatal(err)
	}
	got, info := readAll(t, s, "verify/run-1/shot.png")
	if !bytes.Equal(got, data) || info.Size != int64(len(data)) || info.ContentType != "image/png" {
		t.Errorf("Get = %q %+v", got, info)
	}
	if st, err := s.Stat(ctx, "verify/run-1/shot.png"); err != nil || st != info {
		t.Errorf("Stat = %+v, %v; want %+v", st, err, info)
	}

	if err := s.Put(ctx, "verify/run-1/shot.png", strings.NewReader("v2"), 2, "image/png"); err != nil {
		t.Fatal(err)
	}
	if got, _ := readAll(t, s, "verify/run-1/shot.png"); string(got) != "v2" {
		t.Errorf("overwritten object = %q", got)
	}

	if err := s.Put(ctx, "empty", strings.NewReader(""), 0, ""); err != nil {
		t.Fatal(err)
	}
	if got, info := readAll(t, s, "empty"); len(got) != 0 || info.Size != 0 || info.ContentType != "application/octet-stream" {
		t.Errorf("empty object = %q %+v", got, info)
	}

	if err := s.Delete(ctx, "verify/run-1/shot.png"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, "verify/run-1/shot.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: %v, want ErrNotFound", err)
	}
	if _, err := s.Stat(ctx, "verify/run-1/shot.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stat after Delete: %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "verify/run-1/shot.png"); err != nil {
		t.Errorf("second Delete: %v, want nil", err)
	}
	assertNoTemp(t, root)
}

func TestFSNotFound(t *testing.T) {
	ctx := context.Background()
	s, _ := newFS(t)
	if err := s.Put(ctx, "a/b", strings.NewReader("x"), 1, ""); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"missing", "a", "a/b/c", "x/y"} {
		if _, _, err := s.Get(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v, want ErrNotFound", key, err)
		}
		if _, err := s.Stat(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat(%q) = %v, want ErrNotFound", key, err)
		}
		if err := s.Delete(ctx, key); err != nil {
			t.Errorf("Delete(%q) = %v, want nil", key, err)
		}
	}
	// A prefix of other keys is not an object, and Delete leaves them alone.
	if _, err := s.Stat(ctx, "a/b"); err != nil {
		t.Errorf("a/b gone: %v", err)
	}
}

// M20, D216: a key cannot leave the root or name a temporary file.
func TestFSRefusesKeysOutsideTheRoot(t *testing.T) {
	ctx := context.Background()
	s, root := newFS(t)
	outside := filepath.Join(filepath.Dir(root), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"../secret", "a/../../secret", "/etc/passwd", "a/./b", ".tmp-1", "", `a\..\secret`} {
		if err := s.Put(ctx, key, strings.NewReader("x"), 1, ""); err == nil {
			t.Errorf("Put(%q) succeeded", key)
		}
		if _, _, err := s.Get(ctx, key); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v, want a key error", key, err)
		}
		if err := s.Delete(ctx, key); err == nil {
			t.Errorf("Delete(%q) succeeded", key)
		}
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "secret" {
		t.Errorf("file outside the root changed: %q, %v", b, err)
	}
}

// M20, D216: a failed Put leaves the old object and no temporary file.
func TestFSPutIsAtomic(t *testing.T) {
	ctx := context.Background()
	s, root := newFS(t)
	if err := s.Put(ctx, "k", strings.NewReader("old"), 3, ""); err != nil {
		t.Fatal(err)
	}
	// Fewer bytes than size.
	if err := s.Put(ctx, "k", strings.NewReader("new"), 10, ""); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("short Put = %v, want ErrUnexpectedEOF", err)
	}
	// A reader that fails midway.
	failing := io.MultiReader(strings.NewReader("ne"), errReader{})
	if err := s.Put(ctx, "k", failing, 3, ""); err == nil {
		t.Error("Put of a failing reader succeeded")
	}
	// A canceled context.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Put(canceled, "k", strings.NewReader("new"), 3, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled Put = %v", err)
	}
	if got, _ := readAll(t, s, "k"); string(got) != "old" {
		t.Errorf("object = %q after failed puts, want old", got)
	}
	if err := s.Put(ctx, "k", strings.NewReader("new"), -1, ""); err == nil {
		t.Error("negative size accepted")
	}
	assertNoTemp(t, root)
}

func TestFSPutOnlyReadsSize(t *testing.T) {
	s, _ := newFS(t)
	if err := s.Put(t.Context(), "k", strings.NewReader("abcdef"), 3, ""); err != nil {
		t.Fatal(err)
	}
	if got, info := readAll(t, s, "k"); string(got) != "abc" || info.Size != 3 {
		t.Errorf("object = %q %+v", got, info)
	}
}

func TestNewFSCreatesRoot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	if _, err := NewFS(dir); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Errorf("root not created: %v", err)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFS(filepath.Join(file, "sub")); err == nil {
		t.Error("NewFS below a file succeeded")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func assertNoTemp(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), tempPrefix) {
			t.Errorf("temporary file left: %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
