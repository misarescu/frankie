package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAccess = "AKIATESTACCESS"
	testSecret = "test/secret+key"
	testRegion = "fr-par"
	testBucket = "frankie-evidence-test"
)

var testNow = time.Date(2026, 12, 5, 10, 30, 0, 0, time.UTC)

// fakeS3 is a one-bucket S3 that checks what a real one would: the signature
// (recomputed from the request as received) and that x-amz-content-sha256
// matches the body unless it is UNSIGNED-PAYLOAD.
type fakeS3 struct {
	mu       sync.Mutex
	objects  map[string]fakeObject
	pathMode bool // path-style: /<bucket>/<key>; else the bucket is the host's first label
	requests []fakeRequest
	failWith int // when set, every request gets this status
}

type fakeObject struct {
	data        []byte
	contentType string
}

type fakeRequest struct {
	method, key, payloadHash string
}

func newFakeS3(pathMode bool) *fakeS3 {
	return &fakeS3{objects: map[string]fakeObject{}, pathMode: pathMode}
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)

	var key string
	if f.pathMode {
		rest, ok := strings.CutPrefix(r.URL.Path, "/"+testBucket+"/")
		if !ok {
			s3Error(w, 404, "NoSuchBucket", "no such bucket")
			return
		}
		key = rest
	} else {
		if host, _, _ := strings.Cut(r.Host, "."); host != testBucket {
			s3Error(w, 404, "NoSuchBucket", "no such bucket")
			return
		}
		key = strings.TrimPrefix(r.URL.Path, "/")
	}
	hash := r.Header.Get("X-Amz-Content-Sha256")
	f.requests = append(f.requests, fakeRequest{r.Method, key, hash})

	if err := f.checkSignature(r, hash); err != nil {
		s3Error(w, 403, "SignatureDoesNotMatch", err.Error())
		return
	}
	if hash != unsignedPayload {
		sum := sha256.Sum256(body)
		if hash != hex.EncodeToString(sum[:]) {
			s3Error(w, 400, "XAmzContentSHA256Mismatch", "payload hash differs from the body")
			return
		}
	}
	if f.failWith != 0 {
		s3Error(w, f.failWith, "InternalError", "we encountered an internal error")
		return
	}
	switch r.Method {
	case http.MethodPut:
		f.objects[key] = fakeObject{append([]byte(nil), body...), r.Header.Get("Content-Type")}
		w.WriteHeader(200)
	case http.MethodGet, http.MethodHead:
		o, ok := f.objects[key]
		if !ok {
			s3Error(w, 404, "NoSuchKey", "The specified key does not exist.")
			return
		}
		w.Header().Set("Content-Type", o.contentType)
		w.Header().Set("Content-Length", fmt.Sprint(len(o.data)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(o.data)
		}
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(204)
	default:
		s3Error(w, 405, "MethodNotAllowed", r.Method)
	}
}

// checkSignature signs a copy of the request with only the headers it says it
// signed and compares the Authorization headers.
func (f *fakeS3) checkSignature(r *http.Request, hash string) error {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+testAccess+"/20261205/"+testRegion+"/s3/aws4_request,") {
		return fmt.Errorf("bad credential scope in %q", auth)
	}
	_, signedHeaders, _ := strings.Cut(auth, "SignedHeaders=")
	signedHeaders, _, _ = strings.Cut(signedHeaders, ",")
	check, _ := http.NewRequestWithContext(r.Context(), r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
	check.Host = r.Host
	for name := range strings.SplitSeq(signedHeaders, ";") {
		if name != "host" {
			check.Header.Set(name, r.Header.Get(name))
		}
	}
	signer{accessKey: testAccess, secretKey: testSecret, region: testRegion, service: "s3"}.sign(check, hash, testNow)
	if got := check.Header.Get("Authorization"); got != auth {
		return fmt.Errorf("signature differs:\n got %s\nwant %s", auth, got)
	}
	return nil
}

func s3Error(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, msg)
}

func (f *fakeS3) sawPayloadHash(method string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r.method == method {
			return r.payloadHash
		}
	}
	return ""
}

func newTestS3(t *testing.T, endpoint string, pathStyle bool, client *http.Client) *S3 {
	t.Helper()
	s, err := NewS3(S3Config{Endpoint: endpoint, Region: testRegion, Bucket: testBucket, PathStyle: pathStyle,
		AccessKey: testAccess, SecretKey: testSecret, Client: client, Now: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// roundTrip puts, reads, stats, overwrites and deletes through s.
func roundTrip(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	data := bytes.Repeat([]byte("evidence "), 1000)
	if err := s.Put(ctx, "verify/run-1/shot.png", bytes.NewReader(data), int64(len(data)), "image/png"); err != nil {
		t.Fatal(err)
	}
	got, info := readAll(t, s, "verify/run-1/shot.png")
	if !bytes.Equal(got, data) || info.Size != int64(len(data)) || info.ContentType != "image/png" {
		t.Errorf("Get = %d bytes %+v", len(got), info)
	}
	if st, err := s.Stat(ctx, "verify/run-1/shot.png"); err != nil || st != info {
		t.Errorf("Stat = %+v, %v; want %+v", st, err, info)
	}
	if err := s.Put(ctx, "verify/run-1/shot.png", strings.NewReader("v2"), 2, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if got, info := readAll(t, s, "verify/run-1/shot.png"); string(got) != "v2" || info.ContentType != "text/plain" {
		t.Errorf("overwritten = %q %+v", got, info)
	}
	if err := s.Put(ctx, "empty", strings.NewReader(""), 0, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if got, info := readAll(t, s, "empty"); len(got) != 0 || info.Size != 0 {
		t.Errorf("empty = %q %+v", got, info)
	}
	if err := s.Delete(ctx, "verify/run-1/shot.png"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, "verify/run-1/shot.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
	if _, err := s.Stat(ctx, "verify/run-1/shot.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stat after Delete = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "verify/run-1/shot.png"); err != nil {
		t.Errorf("Delete of a missing key = %v, want nil", err)
	}
}

// M20, D216: path-style addressing; a seekable body is hashed and signed.
func TestS3PathStyle(t *testing.T) {
	fake := newFakeS3(true)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	s := newTestS3(t, srv.URL, true, nil)
	roundTrip(t, s)
	if h := fake.sawPayloadHash("PUT"); h == unsignedPayload || len(h) != 64 {
		t.Errorf("seekable PUT sent x-amz-content-sha256 %q, want the body's hash", h)
	}
}

// M20, D216: virtual-host addressing sends <bucket>.<endpoint host>.
func TestS3VirtualHost(t *testing.T) {
	fake := newFakeS3(false)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	// s3.test and frankie-evidence-test.s3.test resolve to the fake.
	dialer := &net.Dialer{}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}}
	roundTrip(t, newTestS3(t, "http://s3.test", false, client))
}

// onlyReader hides Seek, so a body cannot be hashed in a pass of its own.
type onlyReader struct{ io.Reader }

// M20, D216: a body that cannot seek is buffered and signed over plain HTTP,
// and sent unsigned over TLS, where the transport protects it.
func TestS3PayloadHashByTransport(t *testing.T) {
	data := []byte("response body")
	sum := sha256.Sum256(data)

	plain := newFakeS3(true)
	srv := httptest.NewServer(plain)
	defer srv.Close()
	if err := newTestS3(t, srv.URL, true, nil).Put(t.Context(), "k", onlyReader{bytes.NewReader(data)}, int64(len(data)), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if h := plain.sawPayloadHash("PUT"); h != hex.EncodeToString(sum[:]) {
		t.Errorf("plain HTTP PUT x-amz-content-sha256 = %q, want the body's hash", h)
	}

	secure := newFakeS3(true)
	tlsSrv := httptest.NewTLSServer(secure)
	defer tlsSrv.Close()
	s := newTestS3(t, tlsSrv.URL, true, tlsSrv.Client())
	if err := s.Put(t.Context(), "k", onlyReader{bytes.NewReader(data)}, int64(len(data)), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if h := secure.sawPayloadHash("PUT"); h != unsignedPayload {
		t.Errorf("TLS PUT x-amz-content-sha256 = %q, want %s", h, unsignedPayload)
	}
	if got, _ := readAll(t, s, "k"); !bytes.Equal(got, data) {
		t.Errorf("object = %q", got)
	}
}

func TestS3PutShortBody(t *testing.T) {
	fake := newFakeS3(true)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	s := newTestS3(t, srv.URL, true, nil)
	for name, r := range map[string]io.Reader{
		"seekable":     strings.NewReader("abc"),
		"not seekable": onlyReader{strings.NewReader("abc")},
	} {
		if err := s.Put(t.Context(), "k", r, 10, ""); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: Put = %v, want ErrUnexpectedEOF", name, err)
		}
	}
	if _, err := s.Stat(t.Context(), "k"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a short Put stored something: %v", err)
	}
}

func TestS3PutReadsOnlySize(t *testing.T) {
	fake := newFakeS3(true)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	s := newTestS3(t, srv.URL, true, nil)
	if err := s.Put(t.Context(), "k", strings.NewReader("abcdef"), 3, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := readAll(t, s, "k"); string(got) != "abc" {
		t.Errorf("object = %q, want abc", got)
	}
}

func TestS3Errors(t *testing.T) {
	ctx := context.Background()
	fake := newFakeS3(true)
	srv := httptest.NewServer(fake)
	defer srv.Close()

	t.Run("wrong secret", func(t *testing.T) {
		s, err := NewS3(S3Config{Endpoint: srv.URL, Region: testRegion, Bucket: testBucket, PathStyle: true,
			AccessKey: testAccess, SecretKey: "wrong", Now: func() time.Time { return testNow }})
		if err != nil {
			t.Fatal(err)
		}
		err = s.Put(ctx, "k", strings.NewReader("x"), 1, "")
		if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
			t.Errorf("Put with a wrong secret = %v", err)
		}
	})
	t.Run("server error", func(t *testing.T) {
		fake.mu.Lock()
		fake.failWith = 500
		fake.mu.Unlock()
		defer func() { fake.mu.Lock(); fake.failWith = 0; fake.mu.Unlock() }()
		s := newTestS3(t, srv.URL, true, nil)
		for name, err := range map[string]error{
			"put":    s.Put(ctx, "k", strings.NewReader("x"), 1, ""),
			"delete": s.Delete(ctx, "k"),
			"stat":   func() error { _, err := s.Stat(ctx, "k"); return err }(),
			"get":    func() error { _, _, err := s.Get(ctx, "k"); return err }(),
		} {
			if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "status 500") {
				t.Errorf("%s = %v, want a status 500 error", name, err)
			}
		}
	})
	t.Run("missing bucket is not a missing key", func(t *testing.T) {
		s, err := NewS3(S3Config{Endpoint: srv.URL, Region: testRegion, Bucket: "other-bucket", PathStyle: true,
			AccessKey: testAccess, SecretKey: testSecret, Now: func() time.Time { return testNow }})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Get(ctx, "k"); err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "NoSuchBucket") {
			t.Errorf("Get from a missing bucket = %v", err)
		}
		if err := s.Delete(ctx, "k"); err == nil {
			t.Error("Delete in a missing bucket succeeded")
		}
	})
	t.Run("invalid key", func(t *testing.T) {
		s := newTestS3(t, srv.URL, true, nil)
		for _, key := range []string{"../k", "A", "a//b", ""} {
			if err := s.Put(ctx, key, strings.NewReader("x"), 1, ""); err == nil {
				t.Errorf("Put(%q) succeeded", key)
			}
			if _, _, err := s.Get(ctx, key); err == nil {
				t.Errorf("Get(%q) succeeded", key)
			}
			if err := s.Delete(ctx, key); err == nil {
				t.Errorf("Delete(%q) succeeded", key)
			}
		}
	})
	t.Run("redirect is an error", func(t *testing.T) {
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			s3Error(w, 301, "PermanentRedirect", "use another endpoint")
		}))
		defer redirect.Close()
		_, _, err := newTestS3(t, redirect.URL, true, nil).Get(ctx, "k")
		if err == nil || !strings.Contains(err.Error(), "PermanentRedirect") {
			t.Errorf("Get = %v", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		c, cancel := context.WithCancel(ctx)
		cancel()
		if err := newTestS3(t, srv.URL, true, nil).Put(c, "k", strings.NewReader("x"), 1, ""); !errors.Is(err, context.Canceled) {
			t.Errorf("Put = %v", err)
		}
	})
}

func TestNewS3Validates(t *testing.T) {
	good := S3Config{Endpoint: "https://s3.fr-par.scw.cloud", Region: "fr-par", Bucket: "frankie-evidence-xmischu", AccessKey: "a", SecretKey: "s"}
	if _, err := NewS3(good); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*S3Config){
		"no access key": func(c *S3Config) { c.AccessKey = "" },
		"no secret key": func(c *S3Config) { c.SecretKey = "" },
		"no region":     func(c *S3Config) { c.Region = "" },
		"bad bucket":    func(c *S3Config) { c.Bucket = "a" },
		"bad endpoint":  func(c *S3Config) { c.Endpoint = "s3.fr-par.scw.cloud" },
	} {
		c := good
		mutate(&c)
		if _, err := NewS3(c); err == nil {
			t.Errorf("%s: NewS3 succeeded", name)
		}
	}
}

// TestS3Live runs against a real bucket and is skipped unless
// FRANKIE_OBJECTSTORE_CHECK_ENDPOINT is set; scripts/objectstore-check.sh sets
// it up. It writes, reads, stats and deletes objects under check/ and leaves
// nothing behind. M20, D216, D245.
func TestS3Live(t *testing.T) {
	endpoint := os.Getenv("FRANKIE_OBJECTSTORE_CHECK_ENDPOINT")
	if endpoint == "" {
		t.Skip("FRANKIE_OBJECTSTORE_CHECK_ENDPOINT is not set (see scripts/objectstore-check.sh)")
	}
	s, err := NewS3(S3Config{
		Endpoint: endpoint, Region: os.Getenv("FRANKIE_OBJECTSTORE_CHECK_REGION"), Bucket: os.Getenv("FRANKIE_OBJECTSTORE_CHECK_BUCKET"),
		PathStyle: os.Getenv("FRANKIE_OBJECTSTORE_CHECK_PATH_STYLE") == "true",
		AccessKey: os.Getenv("FRANKIE_OBJECTSTORE_ACCESS_KEY"), SecretKey: os.Getenv("FRANKIE_OBJECTSTORE_SECRET_KEY"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	data := []byte("frankie objectstore check " + time.Now().UTC().Format(time.RFC3339Nano))
	// A seekable body is signed with its hash; one that cannot seek goes
	// unsigned over TLS. Both must be accepted.
	for name, body := range map[string]io.Reader{"seekable": bytes.NewReader(data), "streamed": onlyReader{bytes.NewReader(data)}} {
		key := fmt.Sprintf("check/%s-%d.txt", name, time.Now().UnixNano())
		t.Cleanup(func() { _ = s.Delete(context.WithoutCancel(ctx), key) })
		if err := s.Put(ctx, key, body, int64(len(data)), "text/plain"); err != nil {
			t.Fatalf("%s Put: %v", name, err)
		}
		st, err := s.Stat(ctx, key)
		if err != nil || st.Size != int64(len(data)) || !strings.HasPrefix(st.ContentType, "text/plain") {
			t.Errorf("%s Stat = %+v, %v", name, st, err)
		}
		if got, _ := readAll(t, s, key); !bytes.Equal(got, data) {
			t.Errorf("%s Get = %q, want %q", name, got, data)
		}
		if err := s.Delete(ctx, key); err != nil {
			t.Fatalf("%s Delete: %v", name, err)
		}
		if _, err := s.Stat(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s Stat after Delete = %v, want ErrNotFound", name, err)
		}
	}
}
