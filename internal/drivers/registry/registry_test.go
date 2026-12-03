package registry

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/drivers"
)

const (
	testSHA = "0123456789abcdef0123456789abcdef01234567"
	srcRepo = "org/app"
	dstRepo = "org/app-released"
)

// image puts a single-platform image into f's repo under tag and returns its
// manifest digest.
func image(f *fakeRegistry, repo, tag string, layers ...string) string {
	cfg := f.addBlob(repo, []byte(`{"os":"linux"}`))
	body := map[string]any{"schemaVersion": 2, "mediaType": mtOCIManifest, "config": map[string]string{"digest": cfg}}
	var ls []map[string]string
	for _, l := range layers {
		ls = append(ls, map[string]string{"digest": f.addBlob(repo, []byte(l))})
	}
	body["layers"] = ls
	b, _ := json.Marshal(body)
	return f.addManifest(repo, tag, mtOCIManifest, b)
}

// index puts an index of the given platform images into f's repo under tag.
func index(f *fakeRegistry, repo, tag string, children ...string) (string, []byte) {
	var ms []map[string]string
	for _, c := range children {
		ms = append(ms, map[string]string{"digest": c})
	}
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mtOCIIndex, "manifests": ms})
	return f.addManifest(repo, tag, mtOCIIndex, b), b
}

type env struct {
	reg   *fakeRegistry
	d     *Driver
	creds drivers.StaticCredentials
}

func newEnv(t *testing.T, others ...*fakeRegistry) env {
	reg := newFakeRegistry(t, "reg.test")
	reg.user, reg.pass = "bot", "s3cret"
	creds := drivers.StaticCredentials{
		"ghcr":   {Name: "ghcr", Kind: drivers.CredentialRegistry, Endpoint: "reg.test", Username: "bot", Secret: "s3cret"},
		"wrong":  {Name: "wrong", Kind: drivers.CredentialRegistry, Endpoint: "reg.test", Username: "bot", Secret: "nope"},
		"argocd": {Name: "argocd", Kind: drivers.CredentialArgoCD, Endpoint: "http://argocd"},
	}
	h := serve(t, append([]*fakeRegistry{reg}, others...)...)
	return env{reg: reg, d: New(creds, h), creds: creds}
}

func request(config string, version string) drivers.Request {
	return drivers.Request{
		Stage:      drivers.Stage{Name: "published", Config: json.RawMessage(config)},
		Subject:    drivers.Subject{Repo: "org/app", SHA: testSHA, ReleaseID: uuid.New(), Version: version},
		Deployment: drivers.Deployment{ID: uuid.New(), State: drivers.EmptyState},
	}
}

const sameHostConfig = `{"credential":"ghcr","source":"reg.test/org/app","target":"reg.test/org/app-released"}`

// M17/D209: the release's image is copied by digest, keeping the digest, and
// the version is the target's tag.
func TestPublishCopiesImageByDigest(t *testing.T) {
	e := newEnv(t)
	want := image(e.reg, srcRepo, "sha-0123456", "layer one", "layer two")
	req := request(sameHostConfig, "v1.2.3")

	st, err := e.d.Publish(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	got := e.reg.manifests[dstRepo]["v1.2.3"]
	if digestOf(got.bytes) != want || got.mt != mtOCIManifest {
		t.Errorf("target v1.2.3 = %s (%s), want %s (%s)", digestOf(got.bytes), got.mt, want, mtOCIManifest)
	}
	if _, ok := e.reg.manifests[dstRepo][want]; !ok {
		t.Errorf("target has no manifest by digest %s", want)
	}
	if n := len(e.reg.blobs[dstRepo]); n != 3 {
		t.Errorf("target has %d blobs, want config and two layers", n)
	}
	req.Deployment.State = st
	status, err := e.d.Status(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase != drivers.PhaseReady || !strings.Contains(status.Message, "reg.test/org/app-released:v1.2.3 at "+want) {
		t.Errorf("status = %+v, want ready with the digest", status)
	}
}

// M17/D209: a repeat finds the image and the tags in place and writes nothing.
func TestPublishIsIdempotent(t *testing.T) {
	e := newEnv(t)
	want := image(e.reg, srcRepo, "sha-0123456", "layer")
	req := request(sameHostConfig, "v1.0.0")
	first, err := e.d.Publish(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	before := len(e.reg.requests())
	second, err := e.d.Publish(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Errorf("state changed on repeat: %s then %s", first, second)
	}
	for _, r := range e.reg.requests()[before:] {
		if strings.HasPrefix(r, "PUT") || strings.HasPrefix(r, "POST") {
			t.Errorf("repeat wrote: %s", r)
		}
	}
	if digestOf(e.reg.manifests[dstRepo]["v1.0.0"].bytes) != want {
		t.Error("tag moved")
	}
}

// M17/D209: with no new version, a {version} tag publishes nothing.
func TestPublishWithoutVersionPublishesNothing(t *testing.T) {
	e := newEnv(t)
	image(e.reg, srcRepo, "sha-0123456", "layer")
	req := request(sameHostConfig, "")
	st, err := e.d.Publish(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(e.reg.requests()); n != 0 {
		t.Errorf("%d requests, want none: %v", n, e.reg.requests())
	}
	req.Deployment.State = st
	status, err := e.d.Status(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase != drivers.PhaseReady || !strings.Contains(status.Message, "no new version") {
		t.Errorf("status = %+v, want ready saying there is no new version", status)
	}
}

// M17/D209: a version tag that names another image is refused for good; a
// tag without a placeholder moves.
func TestPublishTagConflict(t *testing.T) {
	e := newEnv(t)
	want := image(e.reg, srcRepo, "sha-0123456", "new layer")
	other := image(e.reg, dstRepo, "v1.0.0", "old layer")
	image(e.reg, dstRepo, "latest", "old layer")

	_, err := e.d.Publish(context.Background(), request(sameHostConfig, "v1.0.0"))
	if !errors.Is(err, drivers.ErrInvalidRequest) {
		t.Fatalf("err = %v, want ErrInvalidRequest", err)
	}
	if digestOf(e.reg.manifests[dstRepo]["v1.0.0"].bytes) != other {
		t.Error("the version tag moved")
	}

	cfg := `{"credential":"ghcr","source":"reg.test/org/app","target":"reg.test/org/app-released","tags":["latest"]}`
	if _, err := e.d.Publish(context.Background(), request(cfg, "")); err != nil {
		t.Fatalf("moving tag: %v", err)
	}
	if digestOf(e.reg.manifests[dstRepo]["latest"].bytes) != want {
		t.Error("latest was not moved to the release's image")
	}
}

// M17/D209: a source that is not there, a login the registry refuses and a
// credential of another kind are the stage's configuration: they fail for good.
func TestPublishConfigErrors(t *testing.T) {
	cases := []struct {
		name, config string
	}{
		{"missing source", `{"credential":"ghcr","source":"reg.test/org/nothing","target":"reg.test/org/app-released"}`},
		{"wrong password", `{"credential":"wrong","source":"reg.test/org/app","target":"reg.test/org/app-released"}`},
		{"wrong credential kind", `{"credential":"argocd","source":"reg.test/org/app","target":"reg.test/org/app-released"}`},
		{"unknown credential", `{"credential":"nope","source":"reg.test/org/app","target":"reg.test/org/app-released"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			image(e.reg, srcRepo, "sha-0123456", "layer")
			_, err := e.d.Publish(context.Background(), request(tc.config, "v1.0.0"))
			if !errors.Is(err, drivers.ErrInvalidConfig) {
				t.Errorf("err = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

// M17/D209: Status is progressing until every tag has the digest.
func TestStatusProgressingUntilTagsAreInPlace(t *testing.T) {
	e := newEnv(t)
	image(e.reg, srcRepo, "sha-0123456", "layer")
	req := request(sameHostConfig, "v1.0.0")
	st, err := e.d.Publish(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	delete(e.reg.manifests[dstRepo], "v1.0.0")
	req.Deployment.State = st
	status, err := e.d.Status(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase != drivers.PhaseProgressing {
		t.Errorf("phase = %s, want progressing", status.Phase)
	}
}

// M17/D209: the driver can publish versions and cannot roll back.
func TestCapabilitiesAndUnsupported(t *testing.T) {
	d := New(nil, nil)
	if c := d.Capabilities(); !c.Versions || c.Rollback || c.Progressive {
		t.Errorf("capabilities = %+v, want versions only", c)
	}
	if _, err := d.Rollback(context.Background(), drivers.Request{}); !errors.Is(err, drivers.ErrUnsupported) {
		t.Errorf("rollback err = %v", err)
	}
	if _, err := d.Promote(context.Background(), drivers.Request{}, drivers.RolloutStep{}); !errors.Is(err, drivers.ErrUnsupported) {
		t.Errorf("promote err = %v", err)
	}
}
