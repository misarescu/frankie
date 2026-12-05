package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// S3Config configures the S3 store.
type S3Config struct {
	// Endpoint is the service URL without bucket or path, e.g.
	// https://s3.fr-par.scw.cloud or http://localhost:9000.
	Endpoint string
	Region   string
	Bucket   string
	// PathStyle sends <endpoint>/<bucket>/<key>; otherwise the bucket is a
	// host label, <bucket>.<endpoint host>/<key>.
	PathStyle bool
	AccessKey string
	SecretKey string
	// Client defaults to one with a five-minute timeout that follows no
	// redirects: a request signed for one host must not go to another.
	Client *http.Client
	// Now defaults to time.Now; tests fix it.
	Now func() time.Time
}

// S3 keeps objects in an S3-compatible bucket, speaking the REST API directly
// with Signature Version 4 and nothing outside the standard library.
type S3 struct {
	endpoint *url.URL
	bucket   string
	path     bool
	signer   signer
	client   *http.Client
	now      func() time.Time
}

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func validateS3(c S3Config) error {
	u, err := url.Parse(c.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return fmt.Errorf("objectstore: s3 endpoint %q must be an http or https URL with a host and no path", c.Endpoint)
	}
	if strings.TrimSpace(c.Region) == "" {
		return errors.New("objectstore: s3 needs region")
	}
	if !bucketName.MatchString(c.Bucket) {
		return fmt.Errorf("objectstore: s3 bucket %q must be 3 to 63 lowercase letters, digits, dots and hyphens", c.Bucket)
	}
	return nil
}

// NewS3 returns the store of the bucket c names.
func NewS3(c S3Config) (*S3, error) {
	if err := validateS3(c); err != nil {
		return nil, err
	}
	if c.AccessKey == "" || c.SecretKey == "" {
		return nil, errors.New("objectstore: s3 needs an access key and a secret key (FRANKIE_OBJECTSTORE_ACCESS_KEY, FRANKIE_OBJECTSTORE_SECRET_KEY)")
	}
	u, _ := url.Parse(c.Endpoint)
	s := &S3{
		endpoint: &url.URL{Scheme: u.Scheme, Host: u.Host},
		bucket:   c.Bucket,
		path:     c.PathStyle,
		signer:   signer{accessKey: c.AccessKey, secretKey: c.SecretKey, region: c.Region, service: "s3"},
		client:   c.Client,
		now:      c.Now,
	}
	if s.client == nil {
		s.client = &http.Client{
			Timeout:       5 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// url is where key lives. A key is valid, so it needs no escaping.
func (s *S3) url(key string) *url.URL {
	u := *s.endpoint
	if s.path {
		u.Path = "/" + s.bucket + "/" + key
	} else {
		u.Host = s.bucket + "." + u.Host
		u.Path = "/" + key
	}
	return &u
}

func (s *S3) do(ctx context.Context, method, key string, body io.Reader, size int64, hdr http.Header, payloadHash string) (*http.Response, error) {
	if body == nil || size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, s.url(key).String(), body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	s.signer.sign(req, payloadHash, s.now())
	return s.client.Do(req)
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if size < 0 {
		return fmt.Errorf("objectstore: put %s: negative size %d", key, size)
	}
	body, hash, err := s.payload(r, size)
	if err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	hdr := http.Header{}
	if contentType != "" {
		hdr.Set("Content-Type", contentType)
	}
	resp, err := s.do(ctx, http.MethodPut, key, body, size, hdr, hash)
	if err != nil {
		return fmt.Errorf("objectstore: put %s: %w", key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return statusError(resp, "put", key)
}

// payload returns the body to send and the x-amz-content-sha256 it needs. A
// seekable reader is hashed in a first pass and rewound, so nothing is
// buffered. Otherwise the body goes unsigned over TLS, and is buffered to be
// hashed over plain HTTP, where an unsigned payload would not be safe.
func (s *S3) payload(r io.Reader, size int64) (io.Reader, string, error) {
	if size == 0 {
		return nil, emptyPayloadHash, nil
	}
	if rs, ok := r.(io.ReadSeeker); ok {
		start, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, "", err
		}
		h := sha256.New()
		if n, err := io.CopyN(h, rs, size); err != nil {
			return nil, "", fmt.Errorf("read %d of %d bytes: %w", n, size, io.ErrUnexpectedEOF)
		}
		if _, err := rs.Seek(start, io.SeekStart); err != nil {
			return nil, "", err
		}
		return io.LimitReader(rs, size), hex.EncodeToString(h.Sum(nil)), nil
	}
	if s.endpoint.Scheme == "https" {
		return io.LimitReader(r, size), unsignedPayload, nil
	}
	buf := make([]byte, size)
	if n, err := io.ReadFull(r, buf); err != nil {
		return nil, "", fmt.Errorf("read %d of %d bytes: %w", n, size, io.ErrUnexpectedEOF)
	}
	sum := sha256.Sum256(buf)
	return bytes.NewReader(buf), hex.EncodeToString(sum[:]), nil
}

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, Info, error) {
	if err := ValidKey(key); err != nil {
		return nil, Info{}, err
	}
	resp, err := s.do(ctx, http.MethodGet, key, nil, 0, nil, emptyPayloadHash)
	if err != nil {
		return nil, Info{}, fmt.Errorf("objectstore: get %s: %w", key, err)
	}
	if err := statusError(resp, "get", key); err != nil {
		_ = resp.Body.Close()
		return nil, Info{}, err
	}
	return resp.Body, objectInfo(resp), nil
}

func (s *S3) Stat(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, err
	}
	resp, err := s.do(ctx, http.MethodHead, key, nil, 0, nil, emptyPayloadHash)
	if err != nil {
		return Info{}, fmt.Errorf("objectstore: stat %s: %w", key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := statusError(resp, "stat", key); err != nil {
		return Info{}, err
	}
	return objectInfo(resp), nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodDelete, key, nil, 0, nil, emptyPayloadHash)
	if err != nil {
		return fmt.Errorf("objectstore: delete %s: %w", key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := statusError(resp, "delete", key); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

func objectInfo(resp *http.Response) Info {
	return Info{Size: resp.ContentLength, ContentType: resp.Header.Get("Content-Type")}
}

// statusError is nil for a 2xx response. A 404 other than a missing bucket is
// ErrNotFound; anything else carries S3's error code and message.
func statusError(resp *http.Response, op, key string) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	_ = xml.Unmarshal(raw, &e)
	if resp.StatusCode == http.StatusNotFound && e.Code != "NoSuchBucket" {
		return fmt.Errorf("objectstore: %s %s: %w", op, key, ErrNotFound)
	}
	return fmt.Errorf("objectstore: %s %s: s3 status %d %s: %s", op, key, resp.StatusCode, e.Code, e.Message)
}
