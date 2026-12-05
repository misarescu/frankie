package domain

import (
	"strings"
	"testing"
)

// M20.1 (D260): the transitions of a preview's status are a table; removed is
// final and every other status can reach it.
func TestPreviewStatusCanMoveTo(t *testing.T) {
	allowed := map[PreviewStatus][]PreviewStatus{
		PreviewQueued:    {PreviewDeploying, PreviewRemoving, PreviewRemoved},
		PreviewDeploying: {PreviewReady, PreviewFailed, PreviewQueued, PreviewRemoving},
		PreviewReady:     {PreviewDeploying, PreviewRemoving},
		PreviewFailed:    {PreviewDeploying, PreviewRemoving},
		PreviewRemoving:  {PreviewRemoved},
		PreviewRemoved:   nil,
	}
	for _, from := range PreviewStatuses {
		for _, to := range PreviewStatuses {
			want := false
			for _, a := range allowed[from] {
				want = want || a == to
			}
			if got := from.CanMoveTo(to); got != want {
				t.Errorf("%s -> %s = %v, want %v", from, to, got, want)
			}
		}
	}
	if PreviewStatus("bogus").CanMoveTo(PreviewReady) || PreviewStatus("bogus").Valid() {
		t.Error("an unknown status moves or is valid")
	}
}

func TestPreviewStatusPredicates(t *testing.T) {
	for _, tc := range []struct {
		s              PreviewStatus
		active, occupy bool
	}{
		{PreviewQueued, true, false},
		{PreviewDeploying, true, true},
		{PreviewReady, true, true},
		{PreviewFailed, true, true},
		{PreviewRemoving, true, true},
		{PreviewRemoved, false, false},
		{"", false, false},
	} {
		if tc.s.Active() != tc.active || tc.s.Occupies() != tc.occupy {
			t.Errorf("%q: active %v occupies %v, want %v %v", tc.s, tc.s.Active(), tc.s.Occupies(), tc.active, tc.occupy)
		}
	}
}

// M20.1 (D260): a key and each host label are DNS labels, never a reserved one.
func TestPreviewKey(t *testing.T) {
	for _, tc := range []struct {
		prefix, slug string
		n            int
		primary      bool
		want         string
	}{
		{"gc", "Goodreads-Clone", 12, true, "gc-12"},
		{"gc", "Goodreads-Clone", 12, false, "gc-goodreads-clone-12"},
		{"GC", "goodreads_api", 3, false, "gc-goodreads-api-3"},
		{"frk", "frankie", 7, false, "frk-frankie-7"},
		{"", "x", 4, true, "pr-4"},
		{"www", "", 1, false, "www-1"},
	} {
		got := PreviewKey(tc.prefix, tc.slug, tc.n, tc.primary)
		if got != tc.want {
			t.Errorf("PreviewKey(%q, %q, %d, %v) = %q, want %q", tc.prefix, tc.slug, tc.n, tc.primary, got, tc.want)
		}
		if !ValidPreviewKey(got) {
			t.Errorf("PreviewKey(%q, %q, %d) = %q is not a valid key", tc.prefix, tc.slug, tc.n, got)
		}
	}
}

func TestPreviewKeyFitsAHostLabel(t *testing.T) {
	long := strings.Repeat("a-very-long-repository-name", 5)
	key := PreviewKey("abcdefghij", long, 123456, false)
	if len(key) > 46 || !strings.HasSuffix(key, "-123456") || !strings.HasPrefix(key, "abcdefghij-") || !ValidPreviewKey(key) {
		t.Errorf("key = %q (%d)", key, len(key))
	}
	name := strings.Repeat("n", MaxPreviewNameLength)
	if host := PreviewHost(key, name, false, "xmischu.org"); len(strings.SplitN(host, ".", 2)[0]) > 63 {
		t.Errorf("host label of %q is over 63", host)
	}
}

func TestPreviewSlugAndHost(t *testing.T) {
	if got := PreviewSlug("misarescu/Goodreads-Clone"); got != "Goodreads-Clone" {
		t.Errorf("slug = %q", got)
	}
	if got := PreviewSlug("solo"); got != "solo" {
		t.Errorf("slug = %q", got)
	}
	for _, tc := range []struct {
		key, name string
		first     bool
		domain    string
		want      string
	}{
		{"gc-12", "app", true, "xmischu.org", "gc-12.xmischu.org"},
		{"gc-12", "admin", false, "xmischu.org", "gc-12-admin.xmischu.org"},
		{"gc-12", "app", true, ".XMischu.org.", "gc-12.xmischu.org"},
		{"gc-12", "app", true, "", ""},
	} {
		if got := PreviewHost(tc.key, tc.name, tc.first, tc.domain); got != tc.want {
			t.Errorf("PreviewHost(%q, %q, %v, %q) = %q, want %q", tc.key, tc.name, tc.first, tc.domain, got, tc.want)
		}
	}
}

func TestValidPreviewName(t *testing.T) {
	for n, want := range map[string]bool{"app": true, "a1": true, "admin2": true, "": false, "1app": false, "App": false,
		"a-b": false, strings.Repeat("a", 16): true, strings.Repeat("a", 17): false} {
		if got := ValidPreviewName(n); got != want {
			t.Errorf("ValidPreviewName(%q) = %v, want %v", n, got, want)
		}
	}
}

func TestValidatePreviewHost(t *testing.T) {
	for host, ok := range map[string]bool{
		"gc-12.xmischu.org":     true,
		"gc-12-app.xmischu.org": true,
		"frankie.xmischu.org":   false,
		"www.xmischu.org":       false,
		"a.b.xmischu.org":       false,
		"gc-12.example.org":     false,
		"GC-12.xmischu.org":     false,
		"-gc.xmischu.org":       false,
		"xmischu.org":           false,
		"gc_12.xmischu.org":     false,
	} {
		err := ValidatePreviewHost(host, "xmischu.org")
		if (err == nil) != ok {
			t.Errorf("ValidatePreviewHost(%q) = %v, want ok=%v", host, err, ok)
		}
	}
	if ValidatePreviewHost("gc-1.xmischu.org", "") == nil {
		t.Error("a host is valid without a domain")
	}
}

func TestPreviewHeadsEqualIgnoresOrder(t *testing.T) {
	a := []PreviewHead{{Repo: "o/a", Number: 1, SHA: "1", Role: PreviewRoleEntry}, {Repo: "o/b", SHA: "2", Role: PreviewRoleDeployed, Base: true}}
	b := []PreviewHead{a[1], a[0]}
	if !PreviewHeadsEqual(a, b) {
		t.Error("the same heads in another order differ")
	}
	c := []PreviewHead{a[0], {Repo: "o/b", SHA: "3", Role: PreviewRoleDeployed, Base: true}}
	if PreviewHeadsEqual(a, c) || PreviewHeadsEqual(a, a[:1]) {
		t.Error("different heads are equal")
	}
	if !PreviewHeadsEqual(nil, []PreviewHead{}) {
		t.Error("no heads differ from no heads")
	}
	p := Preview{Desired: a, Deployed: b}
	if p.NeedsDeploy() {
		t.Error("an equal deployment needs a deploy")
	}
	p.Deployed = c
	if !p.NeedsDeploy() {
		t.Error("a different head needs a deploy")
	}
}

func TestPreviewEntryURL(t *testing.T) {
	p := Preview{Entries: []PreviewEntry{{Name: "app", Host: "gc-1.xmischu.org"}, {Name: "x"}}}
	if e, ok := p.Entry("app"); !ok || e.URL() != "https://gc-1.xmischu.org" {
		t.Errorf("entry app = %+v, %v", e, ok)
	}
	if e, _ := p.Entry("x"); e.URL() != "" {
		t.Errorf("a hostless entry has URL %q", e.URL())
	}
	if _, ok := p.Entry("nope"); ok {
		t.Error("found a missing entry")
	}
}

func TestPreviewRemoveReasonValid(t *testing.T) {
	for _, r := range []PreviewRemoveReason{PreviewRemovedMerged, PreviewRemovedClosed, PreviewRemovedTTL, PreviewRemovedEvicted, PreviewRemovedConfig} {
		if !r.Valid() {
			t.Errorf("%q is not valid", r)
		}
	}
	if PreviewRemoveReason("").Valid() || PreviewRemoveReason("gone").Valid() {
		t.Error("an unknown reason is valid")
	}
}
