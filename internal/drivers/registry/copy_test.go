package registry

import (
	"context"
	"testing"
)

// M17/D209: blobs of the same host are mounted, not downloaded.
func TestPublishMountsOnTheSameHost(t *testing.T) {
	e := newEnv(t)
	image(e.reg, srcRepo, "sha-0123456", "layer")
	if _, err := e.d.Publish(context.Background(), request(sameHostConfig, "v1.0.0")); err != nil {
		t.Fatal(err)
	}
	if n := e.reg.count("POST /v2/org/app-released/blobs/uploads/?from="); n < 2 {
		t.Errorf("%d mount requests, want one for the config and one for the layer: %v", n, e.reg.requests())
	}
	if n := e.reg.count("GET /v2/org/app/blobs/"); n != 0 {
		t.Errorf("%d blob downloads, want none", n)
	}
}

// M17/D209: a refused mount falls back to a streamed copy.
func TestPublishStreamsWhenTheMountIsRefused(t *testing.T) {
	e := newEnv(t)
	e.reg.refuseMount = true
	want := image(e.reg, srcRepo, "sha-0123456", "layer")
	if _, err := e.d.Publish(context.Background(), request(sameHostConfig, "v1.0.0")); err != nil {
		t.Fatal(err)
	}
	if digestOf(e.reg.manifests[dstRepo]["v1.0.0"].bytes) != want {
		t.Error("target tag does not have the source digest")
	}
	if n := e.reg.count("GET /v2/org/app/blobs/"); n != 2 {
		t.Errorf("%d blob downloads, want 2", n)
	}
}

// M17/D209: another host is read anonymously and copied by streaming.
func TestPublishFromAnotherHostIsStreamed(t *testing.T) {
	pub := newFakeRegistry(t, "public.test")
	e := newEnv(t, pub)
	want := image(pub, srcRepo, "sha-0123456", "layer")
	cfg := `{"credential":"ghcr","source":"public.test/org/app","target":"reg.test/org/app-released"}`
	if _, err := e.d.Publish(context.Background(), request(cfg, "v1.0.0")); err != nil {
		t.Fatal(err)
	}
	if digestOf(e.reg.manifests[dstRepo]["v1.0.0"].bytes) != want {
		t.Error("target tag does not have the source digest")
	}
	if e.reg.count("POST /v2/org/app-released/blobs/uploads/?from=") != 0 {
		t.Error("a mount was tried across hosts")
	}
}

// M17/D209: an index is copied with every child manifest and its blobs, under
// the index's own digest.
func TestPublishCopiesIndex(t *testing.T) {
	e := newEnv(t)
	amd := image(e.reg, srcRepo, "amd", "amd layer")
	arm := image(e.reg, srcRepo, "arm", "arm layer")
	want, raw := index(e.reg, srcRepo, "sha-0123456", amd, arm)

	if _, err := e.d.Publish(context.Background(), request(sameHostConfig, "v2.0.0")); err != nil {
		t.Fatal(err)
	}
	got := e.reg.manifests[dstRepo]["v2.0.0"]
	if digestOf(got.bytes) != want || string(got.bytes) != string(raw) || got.mt != mtOCIIndex {
		t.Errorf("target index = %s (%s), want the source's bytes %s", digestOf(got.bytes), got.mt, want)
	}
	for _, c := range []string{amd, arm} {
		if _, ok := e.reg.manifests[dstRepo][c]; !ok {
			t.Errorf("child %s is not in the target", c)
		}
	}
	if n := len(e.reg.blobs[dstRepo]); n != 3 {
		t.Errorf("target has %d blobs, want the shared config and 2 layers", n)
	}
}
