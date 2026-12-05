// Package objectstore keeps blobs, in M20 the evidence of Verify runs
// (screenshots and response bodies, D216), in an S3-compatible bucket or a
// directory. Postgres keeps the references (object keys); the store keeps the
// bytes. A deployment without a store runs without evidence.
package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// ErrNotFound is returned by Get and Stat for a key nothing is stored under.
var ErrNotFound = errors.New("objectstore: not found")

// Info describes a stored object.
type Info struct {
	Size int64
	// ContentType is what Put was given on S3. The filesystem keeps none and
	// reports one guessed from the key's extension, so callers keep the
	// content type with their reference.
	ContentType string
}

// Store keeps objects under keys. Implementations are safe for concurrent use.
type Store interface {
	// Put stores exactly size bytes read from r under key, replacing any
	// object there. It fails when r holds fewer than size bytes. A failed Put
	// leaves the previous object, if any, in place.
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	// Get returns the object under key, or ErrNotFound. The caller closes it.
	Get(ctx context.Context, key string) (io.ReadCloser, Info, error)
	// Stat describes the object under key, or returns ErrNotFound.
	Stat(ctx context.Context, key string) (Info, error)
	// Delete removes the object under key. A missing key is not an error, so a
	// retried delete converges.
	Delete(ctx context.Context, key string) error
}

// Kinds of store.
const (
	KindNone = "none"
	KindFS   = "fs"
	KindS3   = "s3"
)

// Config selects and configures a store. The keys come from the environment
// (FRANKIE_OBJECTSTORE_ACCESS_KEY, FRANKIE_OBJECTSTORE_SECRET_KEY); the rest
// from the control plane's file configuration.
type Config struct {
	// Kind is "s3", "fs", or "none" (also empty): no store.
	Kind string
	// Endpoint is the S3 endpoint URL, e.g. https://s3.fr-par.scw.cloud.
	Endpoint string
	Region   string
	Bucket   string
	// PathStyle addresses <endpoint>/<bucket>/<key> instead of
	// <bucket>.<endpoint>/<key>.
	PathStyle bool
	// Dir is the filesystem store's root.
	Dir       string
	AccessKey string
	SecretKey string
}

// Validate checks the shape of what the file configuration holds: the kind
// and what it needs. It does not look at the keys, which the environment
// supplies; New does.
func (c Config) Validate() error {
	switch c.Kind {
	case "", KindNone:
		return nil
	case KindFS:
		if strings.TrimSpace(c.Dir) == "" {
			return errors.New("objectstore: kind fs needs dir")
		}
		return nil
	case KindS3:
		return validateS3(S3Config{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket})
	default:
		return fmt.Errorf("objectstore: kind %q must be s3, fs or none", c.Kind)
	}
}

// New builds the store the configuration names. It returns a nil Store, and
// no error, when Kind is "none" or empty.
func New(c Config) (Store, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	switch c.Kind {
	case KindFS:
		return NewFS(c.Dir)
	case KindS3:
		return NewS3(S3Config{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, PathStyle: c.PathStyle,
			AccessKey: c.AccessKey, SecretKey: c.SecretKey})
	}
	return nil, nil
}

// segment is one slash-separated part of a key.
var segment = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

const maxKeyLen = 1024

// ValidKey reports why key cannot be used, or nil. A key is slash-separated
// segments of lowercase letters, digits, dots, underscores and hyphens, each
// starting with a letter or digit: no empty segment, no "." or "..", nothing
// that could leave the store's root or collide with a temporary file.
func ValidKey(key string) error {
	if key == "" || len(key) > maxKeyLen {
		return fmt.Errorf("objectstore: key must be 1 to %d bytes", maxKeyLen)
	}
	for seg := range strings.SplitSeq(key, "/") {
		if !segment.MatchString(seg) {
			return fmt.Errorf("objectstore: key %q: segment %q must match %s", key, seg, segment)
		}
	}
	return nil
}
