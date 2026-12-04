package tracker

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// fakeHost records the issue calls the git host tracker makes.
type fakeHost struct {
	kind  domain.GitProviderKind
	calls []string
}

func (f *fakeHost) record(call string) { f.calls = append(f.calls, call) }

func (f *fakeHost) ProviderKind() domain.GitProviderKind { return f.kind }

func (f *fakeHost) ListLabeledIssues(_ context.Context, repo, label string) ([]domain.ExternalIssue, error) {
	f.record("list " + repo + " " + label)
	return []domain.ExternalIssue{{Ref: "r1"}}, nil
}

func (f *fakeHost) SubIssues(_ context.Context, repo string, n int) ([]domain.ExternalIssue, error) {
	f.record("subs " + repo + " " + strconv.Itoa(n))
	return nil, nil
}

func (f *fakeHost) BlockedBy(_ context.Context, repo string, n int) ([]domain.ExternalIssue, error) {
	f.record("blockers " + repo + " " + strconv.Itoa(n))
	return nil, nil
}

func (f *fakeHost) Get(_ context.Context, ref string) (domain.ExternalIssue, error) {
	f.record("get " + ref)
	return domain.ExternalIssue{Ref: ref}, nil
}

func (f *fakeHost) UpdateStatus(_ context.Context, ref string, status domain.IssueStatus) error {
	f.record("status " + ref + " " + string(status))
	return nil
}

func (f *fakeHost) CreateIssue(_ context.Context, repo string, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	f.record("create " + repo + " " + in.Title)
	return domain.ExternalIssue{Ref: "new"}, nil
}

func (f *fakeHost) Comment(_ context.Context, ref, body string) error {
	f.record("comment " + ref + " " + body)
	return nil
}

func (f *fakeHost) UpdateIssueBody(_ context.Context, ref, body string, _ time.Time) (domain.ExternalIssue, error) {
	f.record("body " + ref + " " + body)
	return domain.ExternalIssue{Ref: ref}, nil
}

func TestGitHostKindAndCapabilities(t *testing.T) {
	tests := []struct {
		kind domain.GitProviderKind
		want Capabilities
	}{
		{domain.GitProviderGitHub, Capabilities{SubIssues: true, Blockers: true, BodyUpdate: true}},
		{domain.GitProviderGitLab, Capabilities{Blockers: true, BodyUpdate: true}},
		{domain.GitProviderBitbucket, Capabilities{}},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			g := NewGitHost(&fakeHost{kind: tt.kind}, "o/r")
			if g.Kind() != Kind(tt.kind) {
				t.Errorf("Kind = %q, want %q", g.Kind(), tt.kind)
			}
			if got := g.Capabilities(); got != tt.want {
				t.Errorf("Capabilities = %+v, want %+v", got, tt.want)
			}
			if g.Scope() != "o/r" {
				t.Errorf("Scope = %q", g.Scope())
			}
		})
	}
}

func TestGitHostCalls(t *testing.T) {
	ctx := t.Context()
	host := &fakeHost{kind: domain.GitProviderGitHub}
	g := NewGitHost(host, "o/r")
	issue := domain.ExternalIssue{Ref: "https://github.com/o/other/issues/4", Scope: "o/other", Number: 4}

	if got, err := g.List(ctx, Query{Label: "factory"}); err != nil || len(got) != 1 {
		t.Fatalf("List = %v, %v", got, err)
	}
	if _, err := g.Children(ctx, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := g.BlockedBy(ctx, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Get(ctx, issue.Ref); err != nil {
		t.Fatal(err)
	}
	if err := g.UpdateStatus(ctx, issue.Ref, domain.IssueMerged); err != nil {
		t.Fatal(err)
	}
	if err := g.Comment(ctx, issue.Ref, "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CreateIssue(ctx, domain.NewExternalIssue{Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.UpdateIssueBody(ctx, issue.Ref, "b", time.Time{}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"list o/r factory",
		// Relations follow the issue's own scope; writes go to the bound repository.
		"subs o/other 4", "blockers o/other 4",
		"get " + issue.Ref, "status " + issue.Ref + " merged", "comment " + issue.Ref + " hi",
		"create o/r t", "body " + issue.Ref + " b",
	}
	if len(host.calls) != len(want) {
		t.Fatalf("calls = %q, want %q", host.calls, want)
	}
	for i := range want {
		if host.calls[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, host.calls[i], want[i])
		}
	}
}

func TestGitHostListRefusesAFilter(t *testing.T) {
	host := &fakeHost{kind: domain.GitProviderGitHub}
	_, err := NewGitHost(host, "o/r").List(t.Context(), Query{Label: "factory", Filter: "project = X"})
	if !errors.Is(err, ErrFilterUnsupported) || len(host.calls) != 0 {
		t.Errorf("List = %v after %q, want ErrFilterUnsupported and no call", err, host.calls)
	}
}

type fakeRepos struct {
	repo store.ActiveProjectRepo
	err  error
}

func (f fakeRepos) GetPrimaryRepoForProject(context.Context, uuid.UUID) (store.ActiveProjectRepo, error) {
	return f.repo, f.err
}

type fakeHosts struct {
	host  *fakeHost
	err   error
	asked string
}

func (f *fakeHosts) IssueHostForRepo(_ context.Context, repo string) (connectors.IssueHost, error) {
	f.asked = repo
	if f.err != nil {
		return nil, f.err
	}
	return f.host, nil
}

type fakeNamed struct {
	t   Tracker
	ok  bool
	err error
}

func (f fakeNamed) ForProject(context.Context, uuid.UUID) (Tracker, bool, error) {
	return f.t, f.ok, f.err
}

func TestHostResolverForProject(t *testing.T) {
	ctx := t.Context()
	primary := store.ActiveProjectRepo{FullName: "o/r"}
	named := NewGitHost(&fakeHost{kind: domain.GitProviderGitLab}, "grp/named")
	tests := []struct {
		name      string
		repos     fakeRepos
		hosts     *fakeHosts
		named     Named
		wantScope string
		wantAsked string
		wantErr   error
	}{
		{"primary repository's host", fakeRepos{repo: primary}, &fakeHosts{host: &fakeHost{kind: domain.GitProviderGitHub}}, nil, "o/r", "o/r", nil},
		{"project names no tracker", fakeRepos{repo: primary}, &fakeHosts{host: &fakeHost{kind: domain.GitProviderGitHub}}, fakeNamed{}, "o/r", "o/r", nil},
		{"project names a tracker", fakeRepos{repo: primary}, &fakeHosts{host: &fakeHost{}}, fakeNamed{t: named, ok: true}, "grp/named", "", nil},
		{"named lookup fails", fakeRepos{repo: primary}, &fakeHosts{host: &fakeHost{}}, fakeNamed{err: errBoom}, "", "", errBoom},
		{"no primary repository", fakeRepos{err: store.ErrNotFound}, &fakeHosts{host: &fakeHost{}}, nil, "", "", store.ErrNotFound},
		{"no connection", fakeRepos{repo: primary}, &fakeHosts{err: errBoom}, nil, "", "o/r", errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &HostResolver{Repos: tt.repos, Hosts: tt.hosts, Named: tt.named}
			got, err := r.ForProject(ctx, uuid.New())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ForProject error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil || got.Scope() != tt.wantScope {
				t.Fatalf("ForProject = %v, %v, want scope %q", got, err, tt.wantScope)
			}
			if tt.hosts.asked != tt.wantAsked {
				t.Errorf("host asked for %q, want %q", tt.hosts.asked, tt.wantAsked)
			}
		})
	}
}

var errBoom = errors.New("boom")
