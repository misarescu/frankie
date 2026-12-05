package controlplane

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/auth"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/previewproxy"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

func TestPreviewsDomain_M20_1(t *testing.T) {
	good := map[string]string{"": "", "xmischu.org": "xmischu.org", " Example.ORG ": "example.org", "preview.example.co.uk": "preview.example.co.uk"}
	for in, want := range good {
		if got, err := previewsDomain(in); err != nil || got != want {
			t.Errorf("previewsDomain(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"localhost", "https://xmischu.org", "*.xmischu.org", "xmischu.org:443", ".xmischu.org", "xmischu.org/", "a_b.org", "-a.org", "a b.org"} {
		if _, err := previewsDomain(in); err == nil {
			t.Errorf("previewsDomain(%q) accepted", in)
		}
	}
}

func TestPreviewsListen_M20_1(t *testing.T) {
	if got, err := previewsListen(" :8083 "); err != nil || got != ":8083" {
		t.Errorf("previewsListen = %q, %v", got, err)
	}
	if got, err := previewsListen(""); err != nil || got != "" {
		t.Errorf("empty previewsListen = %q, %v", got, err)
	}
	if _, err := previewsListen("8083"); err == nil {
		t.Error("a listen address without a colon was accepted")
	}
}

func TestValidatePreviews_M20_1(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	ok := Config{PreviewsDomain: "example.org", CredentialsKey: key, Auth: AuthConfig{PublicURL: "https://frankie.example.org"}}
	if err := validatePreviews(ok); err != nil {
		t.Fatalf("a complete configuration was refused: %v", err)
	}
	if err := validatePreviews(Config{}); err != nil {
		t.Errorf("previews off was refused: %v", err)
	}
	for name, mutate := range map[string]func(*Config){
		"no public URL":      func(c *Config) { c.Auth.PublicURL = "" },
		"no credentials key": func(c *Config) { c.CredentialsKey = nil },
		"a short key":        func(c *Config) { c.CredentialsKey = []byte("short") },
		"preview mode":       func(c *Config) { c.Auth.PreviewMode = true },
	} {
		c := ok
		mutate(&c)
		if err := validatePreviews(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStoreAccess_M20_1(t *testing.T) {
	st, err := store.Open(t.Context(), storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := store.Migrate(t.Context(), st.Pool()); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	proj, err := st.CreateProject(ctx, "o/gc", "gc")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateProject(ctx, "o/other", "oth")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, admin bool, m ...store.Membership) domain.User {
		u, err := st.CreateUser(ctx, store.NewUser{Username: name, DisplayName: name, Email: name + "@example.com", Admin: admin, Memberships: m, PasswordHash: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	admin := mk("root", true)
	member := mk("member", false, store.Membership{ProjectID: proj.ID, Role: domain.PresetMember})
	viewer := mk("viewer", false, store.Membership{ProjectID: proj.ID, Role: domain.PresetViewer})
	outsider := mk("outsider", false)
	wrongProject := mk("elsewhere", false, store.Membership{ProjectID: other.ID, Role: domain.PresetMember})

	a := storeAccess{st: st}
	for _, tc := range []struct {
		name string
		u    domain.User
		want bool
	}{{"administrator", admin, true}, {"member", member, true}, {"viewer", viewer, true}, {"outsider", outsider, false}, {"member of another project", wrongProject, false}} {
		got, err := a.CanView(ctx, tc.u.ID, proj.ID)
		if err != nil || got != tc.want {
			t.Errorf("%s: CanView = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if got, err := a.CanView(ctx, uuid.New(), proj.ID); err != nil || got {
		t.Errorf("an unknown person: CanView = %v, %v", got, err)
	}

	// A removed role applies on the next question.
	if _, err := st.RemoveProjectMember(ctx, proj.ID, member.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.CanView(ctx, member.ID, proj.ID); got {
		t.Error("a removed member still sees the project")
	}

	// A disabled person is nobody, and cannot see a thing.
	if _, err := st.SetUserDisabled(ctx, viewer.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PersonByID(ctx, viewer.ID); !errors.Is(err, previewproxy.ErrNoPerson) {
		t.Errorf("a disabled person: %v", err)
	}
	if got, _ := a.CanView(ctx, viewer.ID, proj.ID); got {
		t.Error("a disabled person sees the project")
	}
	if p, err := a.PersonByID(ctx, admin.ID); err != nil || p.Email != "root@example.com" {
		t.Errorf("PersonByID = %+v, %v", p, err)
	}
	if _, err := a.PersonByID(ctx, uuid.New()); !errors.Is(err, previewproxy.ErrNoPerson) {
		t.Errorf("an unknown id: %v", err)
	}

	// A personal token names its owner; a revoked or unknown one names nobody.
	raw, prefix, hash, err := auth.GenerateAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAPIToken(ctx, store.NewAPIToken{UserID: admin.ID, Name: "t", TokenHash: hash, TokenPrefix: prefix}); err != nil {
		t.Fatal(err)
	}
	if p, err := a.PersonByAPIToken(ctx, auth.HashToken(raw)); err != nil || p.ID != admin.ID {
		t.Errorf("PersonByAPIToken = %+v, %v", p, err)
	}
	if _, err := a.PersonByAPIToken(ctx, auth.HashToken("frk_unknown")); !errors.Is(err, previewproxy.ErrNoPerson) {
		t.Errorf("an unknown token: %v", err)
	}
	rawOff, prefixOff, hashOff, _ := auth.GenerateAPIToken()
	if _, err := st.CreateAPIToken(ctx, store.NewAPIToken{UserID: viewer.ID, Name: "t", TokenHash: hashOff, TokenPrefix: prefixOff}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PersonByAPIToken(ctx, auth.HashToken(rawOff)); !errors.Is(err, previewproxy.ErrNoPerson) {
		t.Errorf("a disabled owner's token: %v", err)
	}
}

func TestPreviewLookup_M20_1(t *testing.T) {
	// A host is unknown until a preview names it, shows its status until a
	// deployment is up, and serves its entry's upstream from then on.
	st, err := store.Open(t.Context(), storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := store.Migrate(t.Context(), st.Pool()); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	proj, err := st.CreateProject(ctx, "o/gc", "gc")
	if err != nil {
		t.Fatal(err)
	}
	l := previewLookup{st: st}
	if _, err := l.PreviewByHost(ctx, "gc-7.example.org"); !errors.Is(err, previewproxy.ErrNotFound) {
		t.Fatalf("unknown host: %v", err)
	}
	head := []domain.PreviewHead{{Repo: "o/gc", Number: 7, SHA: "abc", Role: domain.PreviewRoleEntry}}
	p, err := st.UpsertPreviewDesired(ctx, store.PreviewDesired{
		ProjectID: proj.ID, Key: "gc-7", AnchorRepo: "o/gc", AnchorNumber: 7, Desired: head,
		Entries: []domain.PreviewEntry{{Name: "app", Repo: "o/gc", Host: "gc-7.example.org", Upstream: "http://web.svc/pr-7"}},
		TTL:     time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.PreviewByHost(ctx, "gc-7.example.org")
	if err != nil || got.Ready || got.Status != "queued" || got.ProjectPrefix != "gc" || got.Upstream != "http://web.svc/pr-7" {
		t.Fatalf("queued = %+v, %v", got, err)
	}
	if _, err := st.TransitionPreview(ctx, p.ID, domain.PreviewQueued, domain.PreviewDeploying, store.PreviewUpdate{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TransitionPreview(ctx, p.ID, domain.PreviewDeploying, domain.PreviewReady, store.PreviewUpdate{Deployed: head}); err != nil {
		t.Fatal(err)
	}
	got, err = l.PreviewByHost(ctx, "gc-7.example.org")
	if err != nil || !got.Ready || got.Key != "gc-7" || got.ProjectID != proj.ID {
		t.Fatalf("ready = %+v, %v", got, err)
	}
}
