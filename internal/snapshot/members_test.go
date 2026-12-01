package snapshot

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/misarescu/frankie/internal/config"
)

// repoSet is a FileReader over several repositories, each at its own commit.
type repoSet map[string]*memberRepo

type memberRepo struct {
	sha    string
	files  map[string]string
	broken bool
}

func (s repoSet) ResolveRef(_ context.Context, repo, ref string) (string, error) {
	r, ok := s[repo]
	if !ok || r.broken {
		return "", errors.New("github: 502 for " + repo)
	}
	return r.sha, nil
}

func (s repoSet) FileAt(_ context.Context, repo, path, _ string) ([]byte, bool, error) {
	content, ok := s[repo].files[path]
	return []byte(content), ok, nil
}

func TestWithMembers(t *testing.T) {
	const mobileSHA = "2222222222222222222222222222222222222222"
	repos := repoSet{
		"acme/app": {sha: baseSHA, files: map[string]string{config.ProtectedPathsFile: "paths:\n  - infra/**\n"}},
		"acme/mobile": {sha: mobileSHA, files: map[string]string{
			config.ProtectedPathsFile: "paths:\n  - ios/Signing/**\n",
			config.ProjectConfigPath:  "workflow: not-read\negress:\n  allow: [registry.npmjs.org]\n",
		}},
	}
	primary, err := Resolve(t.Context(), repos["acme/app"].asReader(), "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	list := []MemberRepo{{Repo: "acme/mobile", BaseBranch: "main"}, {Repo: "acme/app", BaseBranch: "main", Primary: true}}
	s, err := primary.WithMembers(t.Context(), repos, list)
	if err != nil {
		t.Fatal(err)
	}

	if len(s.Members) != 2 || s.Members[0].Repo != "acme/mobile" || s.Members[1].Repo != "acme/app" {
		t.Fatalf("members = %+v, want the given order", s.Members)
	}
	mobile, _ := s.MemberFor("acme/mobile")
	if mobile.BaseSHA != mobileSHA {
		t.Errorf("mobile base = %s, want its own commit %s", mobile.BaseSHA, mobileSHA)
	}
	if !slices.Contains(mobile.ProtectedPaths, "ios/Signing/**") || !slices.Contains(mobile.ProtectedPaths, ".factory/**") {
		t.Errorf("mobile protected paths = %v, want the defaults and its own", mobile.ProtectedPaths)
	}
	if slices.Contains(mobile.ProtectedPaths, "infra/**") {
		t.Errorf("mobile protected paths = %v: the primary's own patterns must not apply to a member", mobile.ProtectedPaths)
	}
	if !slices.Equal(mobile.EgressAllow, []string{"registry.npmjs.org"}) {
		t.Errorf("mobile egress = %v", mobile.EgressAllow)
	}
	app, _ := s.MemberFor("acme/app")
	if app.BaseSHA != baseSHA || !slices.Contains(app.ProtectedPaths, "infra/**") || len(app.EgressAllow) != 0 {
		t.Errorf("app member = %+v, want the primary's", app)
	}
	if s.Workflow.Name != primary.Workflow.Name {
		t.Errorf("a member's config must not change the workflow: %q", s.Workflow.Name)
	}
}

func TestWithMembersInvalidAndUnreadable(t *testing.T) {
	primary := Snapshot{BaseSHA: baseSHA}
	list := []MemberRepo{{Repo: "acme/app", BaseBranch: "main", Primary: true}, {Repo: "acme/mobile", BaseBranch: "main"}}

	bad := repoSet{"acme/mobile": {sha: baseSHA, files: map[string]string{config.ProtectedPathsFile: "paths: [\"[\"]\n"}}}
	if _, err := primary.WithMembers(t.Context(), bad, list); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid protected paths: %v, want ErrInvalid", err)
	}
	down := repoSet{"acme/mobile": {broken: true}}
	if _, err := primary.WithMembers(t.Context(), down, list); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("unreadable member: %v, want a read error (retried), not ErrInvalid", err)
	}
}

// asReader serves the repository's files as the single-repository fake does.
func (m *memberRepo) asReader() FileReader {
	return &repo{files: m.files}
}
