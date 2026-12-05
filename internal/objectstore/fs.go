package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"syscall"
)

// FS keeps objects as files under a root directory: the key "a/b.png" is the
// file <root>/a/b.png. It serves the concrete profile, on a volume.
type FS struct {
	root string
}

// NewFS opens the store at dir, creating it when missing.
func NewFS(dir string) (*FS, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("objectstore: fs root %q: %w", dir, err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("objectstore: fs root: %w", err)
	}
	return &FS{root: abs}, nil
}

// file is the path of key. The key is valid, so it holds no "..", no empty or
// hidden segment and no absolute prefix, and the path stays under the root.
func (s *FS) file(key string) (string, error) {
	if err := ValidKey(key); err != nil {
		return "", err
	}
	return filepath.Join(s.root, filepath.FromSlash(key)), nil
}

// tempPrefix starts the name of a file being written. A key segment cannot
// start with a dot, so no object has such a name.
const tempPrefix = ".tmp-"

func (s *FS) Put(ctx context.Context, key string, r io.Reader, size int64, _ string) (err error) {
	dst, err := s.file(key)
	if err != nil {
		return err
	}
	if size < 0 {
		return fmt.Errorf("objectstore: put %s: negative size %d", key, size)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	n, err := io.Copy(tmp, io.LimitReader(&ctxReader{ctx, r}, size))
	if err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	if n != size {
		return fmt.Errorf("objectstore: put %s: read %d bytes, want %d: %w", key, n, size, io.ErrUnexpectedEOF)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	if err := os.Chmod(tmp.Name(), 0o640); err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	return nil
}

func (s *FS) Get(ctx context.Context, key string) (io.ReadCloser, Info, error) {
	p, err := s.file(key)
	if err != nil {
		return nil, Info{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, Info{}, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, Info{}, notFound(key, err)
	}
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		_ = f.Close()
		if err == nil {
			err = fs.ErrNotExist // a key that is only a prefix of others
		}
		return nil, Info{}, notFound(key, err)
	}
	return f, info(key, st.Size()), nil
}

func (s *FS) Stat(ctx context.Context, key string) (Info, error) {
	p, err := s.file(key)
	if err != nil {
		return Info{}, err
	}
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return Info{}, notFound(key, err)
	}
	if st.IsDir() {
		return Info{}, notFound(key, fs.ErrNotExist)
	}
	return info(key, st.Size()), nil
}

func (s *FS) Delete(ctx context.Context, key string) error {
	p, err := s.file(key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("objectstore: delete %s: %w", key, err)
	}
	return nil
}

func info(key string, size int64) Info {
	ct := mime.TypeByExtension(path.Ext(key))
	if ct == "" {
		ct = "application/octet-stream"
	}
	return Info{Size: size, ContentType: ct}
}

// notFound maps a missing file, or a key below a file, to ErrNotFound.
func notFound(key string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("objectstore: %s: %w", key, ErrNotFound)
	}
	return fmt.Errorf("objectstore: %s: %w", key, err)
}

// ctxReader stops a copy when its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
