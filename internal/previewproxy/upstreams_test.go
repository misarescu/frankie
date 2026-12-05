package previewproxy

import "testing"

func TestValidateUpstreamGlobs_M20_1(t *testing.T) {
	good := [][]string{
		nil,
		{"goodreads-previews.stages.svc.cluster.local"},
		{"*.frankie-pr-*.svc.cluster.local", "*.svc.cluster.local", "10.*", "*"},
		{" Frankie-Web.Example.org "},
	}
	for _, g := range good {
		if _, err := ValidateUpstreamGlobs(g); err != nil {
			t.Errorf("%q refused: %v", g, err)
		}
	}
	if got, _ := ValidateUpstreamGlobs([]string{" Frankie-Web.Example.org "}); got[0] != "frankie-web.example.org" {
		t.Errorf("not normalized: %q", got)
	}
	for _, bad := range []string{"", "http://x.svc", "x.svc:80", "x.svc/path", "a b", "x..svc", ".svc", "svc.", "-x", "x_y", "[a]", "a?b", "a,b"} {
		if _, err := ValidateUpstreamGlobs([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestUpstreamAllowed_M20_1(t *testing.T) {
	globs := []string{"goodreads-previews.stages.svc.cluster.local", "*.frankie-pr-*.svc.cluster.local"}
	cases := map[string]bool{
		"goodreads-previews.stages.svc.cluster.local":  true,
		"GoodReads-Previews.Stages.svc.cluster.local.": true,
		"frankie-web.frankie-pr-12.svc.cluster.local":  true,
		"evil.org": false,
		"goodreads-previews.stages.svc.cluster.local.evil": false,
		"x.frankie-pr-12.svc.cluster.local.evil.org":       false,
		"frankie-pr-12.svc.cluster.local":                  false,
		"":                                                 false,
	}
	for host, want := range cases {
		if got := UpstreamAllowed(globs, host); got != want {
			t.Errorf("UpstreamAllowed(%q) = %v, want %v", host, got, want)
		}
	}
	if UpstreamAllowed(nil, "frankie-web.svc.cluster.local") {
		t.Error("an empty list allowed a host")
	}
}
