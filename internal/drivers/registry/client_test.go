package registry

import "testing"

func TestParseChallenge(t *testing.T) {
	scheme, p := parseChallenge(`Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:o/a:pull"`)
	if scheme != "bearer" || p["realm"] != "https://ghcr.io/token" || p["service"] != "ghcr.io" || p["scope"] != "repository:o/a:pull" {
		t.Errorf("got %q %v", scheme, p)
	}
	if scheme, _ := parseChallenge(`Basic realm="registry"`); scheme != "basic" {
		t.Errorf("scheme = %q, want basic", scheme)
	}
}

func TestDigestOf(t *testing.T) {
	if got := digestOf([]byte("")); got != "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("digestOf(empty) = %s", got)
	}
}
