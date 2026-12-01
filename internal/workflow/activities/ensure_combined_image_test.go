package activities

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/images"
)

const (
	repoWeb    = "misarescu/Goodreads-Clone"
	repoMobile = "misarescu/GoodreadsCloneMobile"
)

func twoMemberFiles() map[string]map[string]string {
	web := depsRepo()
	mobile := map[string]string{"mise.toml": "[tools]\nnode = \"22\"\n", "mise.lock": "lock", "pubspec.yaml": "name: m\n"}
	return map[string]map[string]string{repoWeb: web, repoMobile: mobile}
}

func combinedActivities(t *testing.T, repos map[string]map[string]string) (*Activities, *memBuilder) {
	t.Helper()
	a, b := toolchainActivities(t, nil)
	a.GitHub = fakeRepos(t, repos)
	return a, b
}

func combinedRequest(repos ...string) CombinedImageRequest {
	req := CombinedImageRequest{IssueKey: "gc-1"}
	for _, r := range repos {
		req.Members = append(req.Members, CombinedImageMember{Repo: r, Ref: "main"})
	}
	return req
}

func ensureCombined(t *testing.T, a *Activities, req CombinedImageRequest) (string, error) {
	t.Helper()
	val, err := activityEnv(a).ExecuteActivity(a.EnsureCombinedToolchainImage, req)
	if err != nil {
		return "", err
	}
	var ref string
	if err := val.Get(&ref); err != nil {
		t.Fatal(err)
	}
	return ref, nil
}

// combinedBuilds counts the builds of combined images.
func combinedBuilds(b *memBuilder) (n int) {
	for _, r := range b.builds {
		if _, ok := r.Spec.(images.Combined); ok {
			n++
		}
	}
	return n
}

// M15 (D164): one repository has nothing to combine; its own image is the
// answer, and no combined image is built.
func TestEnsureCombinedToolchainImageOfOneMemberIsItsOwn(t *testing.T) {
	a, b := combinedActivities(t, twoMemberFiles())
	own, err := ensure(t, a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ensureCombined(t, a, combinedRequest(repoWeb))
	if err != nil {
		t.Fatal(err)
	}
	if got != own || !strings.HasPrefix(got, "localhost:30500/dependencies/misarescu/goodreads-clone@sha256:") {
		t.Errorf("image %q, want the repo's own %q", got, own)
	}
	if combinedBuilds(b) != 0 || len(b.builds) != 2 {
		t.Errorf("builds %d (combined %d); want the toolchain and dependency images only, built once", len(b.builds), combinedBuilds(b))
	}
}

// M15 (D164): two repositories run in one image built from both toolchains,
// once; the same set reuses it, and a rebuilt member makes a new one without
// rebuilding the other.
func TestEnsureCombinedToolchainImageBuildsOnceAndReuses(t *testing.T) {
	repos := twoMemberFiles()
	a, b := combinedActivities(t, repos)
	first, err := ensureCombined(t, a, combinedRequest(repoWeb, repoMobile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, "localhost:30500/combined/") {
		t.Fatalf("ref = %q; want the combined image", first)
	}
	// Web: toolchain and dependencies; Mobile: toolchain; then the combined image.
	if tc, dp := builtKinds(b); tc != 2 || dp != 1 || combinedBuilds(b) != 1 {
		t.Fatalf("built %d toolchain, %d dependency, %d combined images", tc, dp, combinedBuilds(b))
	}
	c := b.builds[len(b.builds)-1].Spec.(images.Combined)
	if c.Base != "ghcr.io/misarescu/frankie-runner:sha-abc" || len(c.Members) != 2 {
		t.Fatalf("combined = %+v", c)
	}
	web, mobile := c.Members[0], c.Members[1]
	if web.Repo != repoWeb || web.Dependencies == nil || web.Run != "mise run deps:warm" || web.Files["go.mod"] == nil || web.Files["mise.toml"] == nil {
		t.Errorf("web member = %+v", web)
	}
	if mobile.Repo != repoMobile || mobile.Dependencies != nil || string(mobile.Files["mise.lock"]) != "lock" || mobile.Files["pubspec.yaml"] != nil {
		t.Errorf("mobile member = %+v; want its toolchain files only", mobile)
	}

	// The same set, the repositories in another order: nothing builds.
	second, err := ensureCombined(t, a, combinedRequest(repoMobile, repoWeb))
	if err != nil || second != first || len(b.builds) != 4 {
		t.Fatalf("second = %q, %v, builds %d; want the first image and no build", second, err, len(b.builds))
	}

	// Mobile's toolchain changes: its image and the combined one are rebuilt, Web's is not.
	repos[repoMobile]["mise.toml"] = "[tools]\nnode = \"24\"\n"
	a.GitHub = fakeRepos(t, repos)
	third, err := ensureCombined(t, a, combinedRequest(repoWeb, repoMobile))
	if err != nil || third == first {
		t.Fatalf("third = %q, %v; want a new image", third, err)
	}
	if tc, dp := builtKinds(b); tc != 3 || dp != 1 || combinedBuilds(b) != 2 {
		t.Errorf("built %d toolchain, %d dependency, %d combined images", tc, dp, combinedBuilds(b))
	}
}

// A member declaring no toolchain contributes nothing: with one other left,
// that one's own image is the step's.
func TestEnsureCombinedToolchainImageSkipsMembersWithoutToolchain(t *testing.T) {
	repos := twoMemberFiles()
	delete(repos[repoMobile], "mise.toml")
	a, b := combinedActivities(t, repos)
	got, err := ensureCombined(t, a, combinedRequest(repoWeb, repoMobile))
	if err != nil || !strings.HasPrefix(got, "localhost:30500/dependencies/misarescu/goodreads-clone@") || combinedBuilds(b) != 0 {
		t.Errorf("image %q, %v, combined builds %d", got, err, combinedBuilds(b))
	}
	delete(repos[repoWeb], "mise.toml")
	delete(repos[repoWeb], ".factory/config.yaml")
	a.GitHub = fakeRepos(t, repos)
	if got, err := ensureCombined(t, a, combinedRequest(repoWeb, repoMobile)); err != nil || got != "" {
		t.Errorf("image %q, %v; want the base image", got, err)
	}
}

func TestEnsureCombinedToolchainImageNeedsMembers(t *testing.T) {
	a, _ := combinedActivities(t, twoMemberFiles())
	_, err := ensureCombined(t, a, CombinedImageRequest{})
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || !app.NonRetryable() {
		t.Errorf("err = %v; want a non-retryable error", err)
	}
	a.Toolchain = nil
	if got, err := ensureCombined(t, a, combinedRequest(repoWeb, repoMobile)); err != nil || got != "" {
		t.Errorf("toolchain images not configured: image %q, %v", got, err)
	}
}

// A member's declaration the repo got wrong is not retried, and the same
// repository twice is refused rather than built.
func TestEnsureCombinedToolchainImageRefusesWhatCannotBeBuilt(t *testing.T) {
	repos := twoMemberFiles()
	repos[repoMobile][".factory/config.yaml"] = "dependencies: {files: [pom.xml], run: mvn -q dependency:go-offline}\n"
	a, _ := combinedActivities(t, repos)
	_, err := ensureCombined(t, a, combinedRequest(repoWeb, repoMobile))
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || !app.NonRetryable() {
		t.Errorf("err = %v; want a non-retryable configuration error", err)
	}
	a, b := combinedActivities(t, twoMemberFiles())
	_, err = ensureCombined(t, a, combinedRequest(repoWeb, repoWeb))
	if !errors.As(err, &app) || !app.NonRetryable() || combinedBuilds(b) != 0 {
		t.Errorf("err = %v, combined builds %d; want the repeated repository refused", err, combinedBuilds(b))
	}
}

// D80 and D164: builds reach the hosts the project adds and every member's own.
func TestEnsureCombinedToolchainImageBuildsWithEveryMembersEgress(t *testing.T) {
	repos := twoMemberFiles()
	repos[repoWeb][".factory/config.yaml"] += "egress:\n  allow: [nodejs.org]\n"
	repos[repoMobile][".factory/config.yaml"] = "egress:\n  allow: [pub.dev, nodejs.org]\n"
	a, b := combinedActivities(t, repos)
	s := egressSigner(t)
	a.Egress, a.Agent.EgressProxyURL = s, "http://proxy:3128"
	req := combinedRequest(repoWeb, repoMobile)
	req.EgressAllow = []string{"registry.npmjs.org"}
	if _, err := ensureCombined(t, a, req); err != nil {
		t.Fatal(err)
	}
	if combinedBuilds(b) != 1 {
		t.Fatalf("builds = %d", len(b.builds))
	}
	for _, r := range b.builds {
		g, ok := egressGrant(t, s, r.EgressProxyURL)
		if !ok || !slices.Equal(g.Hosts, []string{"nodejs.org", "pub.dev", "registry.npmjs.org"}) {
			t.Errorf("%T build: grant %+v, ok %v; want the union of the hosts", r.Spec, g, ok)
		}
	}
}

// D93: a step waiting for the combined image sees it build, with the log.
func TestEnsureCombinedToolchainImageRecordsTheBuild(t *testing.T) {
	a, _ := combinedActivities(t, twoMemberFiles())
	st, in := readyIssue(t)
	a.Store = st
	in.Repo = testInput.Repo
	run := startedRun(t, a, in)
	step := runningAgentStep(t, a, run)
	req := combinedRequest(repoWeb, repoMobile)
	req.RunID, req.StepRunID = run.RunID, step
	if _, err := ensureCombined(t, a, req); err != nil {
		t.Fatal(err)
	}
	events, _ := st.ListRunEvents(t.Context(), uuid.MustParse(run.RunID), 0, 100)
	var got []string
	for _, e := range events {
		if e.Type != domain.EventImageBuild {
			continue
		}
		var b domain.ImageBuild
		_ = json.Unmarshal(e.Payload, &b)
		got = append(got, b.Image+" "+b.Status)
		if b.Image == "combined" && !strings.HasPrefix(b.Tag, "cb-") {
			t.Errorf("combined build tag %q", b.Tag)
		}
	}
	want := "toolchain building|toolchain built|dependencies building|dependencies built|toolchain building|toolchain built|combined building|combined built"
	if strings.Join(got, "|") != want {
		t.Errorf("events = %q, want %q", got, want)
	}
}
