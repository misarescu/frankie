package activities

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
)

// refRecorder records the refs a toolchain's files are read at, as repo@ref.
type refRecorder struct {
	connectors.Provider
	refs *[]string
}

func (r refRecorder) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	*r.refs = append(*r.refs, repo+"@"+ref)
	return r.Provider.ResolveRef(ctx, repo, ref)
}

func ensureRepos(t *testing.T, a *Activities, in IssueRunInput, branch string) string {
	t.Helper()
	val, err := activityEnv(a).ExecuteActivity(a.EnsureReposStepImage, in, uuid.Nil.String(), uuid.Nil.String(), branch) // no step to record a build on
	if err != nil {
		t.Fatal(err)
	}
	var ref string
	if err := val.Get(&ref); err != nil {
		t.Fatal(err)
	}
	return ref
}

// M15 (D164, D175): an agent step across repositories runs in the combined
// image, built from each repository's toolchain as the step starts in it: the
// issue's branch where the repository has one, its base branch where not.
func TestEnsureReposStepImageCombinesTheRepositoriesAtTheirStartPoints(t *testing.T) {
	const mobileBranchHead = "0123456789abcdef0123456789abcdef01234567"
	repos := twoMemberFiles()
	repos[repoMobile]["branch:agent/gc-1/add-search"] = mobileBranchHead
	a, b := combinedActivities(t, repos)
	var refs []string
	a.GitHub = refRecorder{Provider: a.GitHub, refs: &refs}
	in := testInput
	in.Repos = []RepoRef{{FullName: repoWeb, BaseBranch: "main", Primary: true}, {FullName: repoMobile, BaseBranch: "develop"}}

	got := ensureRepos(t, a, in, "agent/gc-1/add-search")
	if !strings.HasPrefix(got, "localhost:30500/combined/") || combinedBuilds(b) != 1 {
		t.Fatalf("image %q, combined builds %d; want the combined image, built once", got, combinedBuilds(b))
	}
	for _, want := range []string{repoWeb + "@main", repoMobile + "@" + mobileBranchHead} {
		if !slices.Contains(refs, want) {
			t.Errorf("toolchain read at %v, want %s", refs, want)
		}
	}
	if slices.Contains(refs, repoMobile+"@develop") {
		t.Errorf("toolchain read at %v: the member has the issue's branch, so its files come from there", refs)
	}
	// The same step again reuses it.
	if again := ensureRepos(t, a, in, "agent/gc-1/add-search"); again != got || combinedBuilds(b) != 1 {
		t.Errorf("again %q, combined builds %d", again, combinedBuilds(b))
	}
}

// One repository is the single-repository step's image.
func TestEnsureReposStepImageOfOneRepositoryIsItsOwn(t *testing.T) {
	a, b := combinedActivities(t, twoMemberFiles())
	own, err := ensure(t, a)
	if err != nil {
		t.Fatal(err)
	}
	// ensure asks for testInput's repository; the activity treats an input without several repositories alike.
	if got := ensureRepos(t, a, testInput, "agent/gc-1/add-search"); got != own || combinedBuilds(b) != 0 {
		t.Errorf("image %q, want %q and no combined build", got, own)
	}
}
