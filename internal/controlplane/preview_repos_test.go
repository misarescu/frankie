package controlplane

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/previewcheck"
	"github.com/misarescu/frankie/internal/store"
)

// D190: the preview checks poll a repository once however many projects link
// it. A repository that is the primary of a project is checked against its own
// configuration; one that is only a member is not deployed by any stage, and
// reads the configuration of the first project, by name, that links it.
func TestPreviewRepos(t *testing.T) {
	app, gateway := uuid.New(), uuid.New()
	link := func(project uuid.UUID, name string, repo string, primary bool, pos int) store.ActiveProjectRepo {
		return store.ActiveProjectRepo{ProjectID: project, ProjectName: name, FullName: repo, BaseBranch: "main", Provider: domain.GitProviderGitHub, Primary: primary, Position: pos}
	}
	repo := func(name string) previewcheck.Repo {
		return previewcheck.Repo{Name: name, BaseBranch: "main", Provider: domain.GitProviderGitHub}
	}
	member := func(name, configRepo string) previewcheck.Repo {
		r := repo(name)
		r.ConfigRepo, r.ConfigBranch, r.NotDeployed = configRepo, "main", true
		return r
	}

	tests := []struct {
		name   string
		linked []store.ActiveProjectRepo
		want   []previewcheck.Repo
	}{
		{"a project of one repository", []store.ActiveProjectRepo{link(app, "app", "acme/app", true, 0)}, []previewcheck.Repo{repo("acme/app")}},
		{"a member reads its project's primary", []store.ActiveProjectRepo{
			link(app, "app", "acme/app", true, 0), link(app, "app", "acme/mobile", false, 1)},
			[]previewcheck.Repo{repo("acme/app"), member("acme/mobile", "acme/app")}},
		{"a repository in two projects is polled once", []store.ActiveProjectRepo{
			link(app, "app", "acme/app", true, 0), link(app, "app", "acme/proto", false, 1),
			link(gateway, "gateway", "acme/gateway", true, 0), link(gateway, "gateway", "acme/proto", false, 1)},
			[]previewcheck.Repo{repo("acme/app"), member("acme/proto", "acme/app"), repo("acme/gateway")}},
		{"a primary that another project links as a member is its own", []store.ActiveProjectRepo{
			link(app, "app", "acme/app", true, 0),
			link(gateway, "gateway", "acme/gateway", true, 0), link(gateway, "gateway", "acme/app", false, 1)},
			[]previewcheck.Repo{repo("acme/app"), repo("acme/gateway")}},
		{"a primary listed after a member link of it is still its own", []store.ActiveProjectRepo{
			link(app, "app", "acme/app", true, 0), link(app, "app", "acme/gateway", false, 1),
			link(gateway, "gateway", "acme/gateway", true, 0)},
			[]previewcheck.Repo{repo("acme/app"), repo("acme/gateway")}},
		{"case does not make two", []store.ActiveProjectRepo{
			link(app, "app", "acme/app", true, 0), link(app, "app", "Acme/Proto", false, 1),
			link(gateway, "gateway", "acme/gateway", true, 0), link(gateway, "gateway", "acme/proto", false, 1)},
			[]previewcheck.Repo{repo("acme/app"), member("Acme/Proto", "acme/app"), repo("acme/gateway")}},
		{"nothing linked", nil, []previewcheck.Repo{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := previewRepos(tc.linked); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("previewRepos = %+v\nwant %+v", got, tc.want)
			}
		})
	}
}
