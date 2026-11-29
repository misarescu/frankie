package flagd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

const flagsPath = "apps/goodreads/staging/flags.json"

const initialFlags = `{
  "$schema": "https://flagd.dev/schema/v0/flags.json",
  "flags": {
    "dark-mode": {
      "defaultVariant": "on",
      "state": "ENABLED",
      "variants": {"on": true, "off": false}
    }
  }
}
`

// gitopsRepo is a GitOps repository with one flag file.
type gitopsRepo struct {
	content  string
	version  int
	writes   int
	reads    int
	messages []string
	// afterRead runs once after a read, to change the file under the driver.
	afterRead func(*gitopsRepo)
}

func newGitopsRepo(content string) *gitopsRepo { return &gitopsRepo{content: content} }

func (g *gitopsRepo) ReadFile(_ context.Context, repo, path, ref string) (domain.RepoFile, bool, error) {
	if repo != "misarescu/Goodreads-CD" || path != flagsPath || ref != "main" {
		return domain.RepoFile{}, false, nil
	}
	g.reads++
	f := domain.RepoFile{Content: []byte(g.content), BlobSHA: fmt.Sprintf("blob-%d", g.version)}
	if g.afterRead != nil {
		hook := g.afterRead
		g.afterRead = nil
		hook(g)
	}
	return f, true, nil
}

func (g *gitopsRepo) WriteFile(_ context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error) {
	if repo != "misarescu/Goodreads-CD" || path != flagsPath || branch != "main" {
		return "", fmt.Errorf("write to %s %s %s", repo, path, branch)
	}
	if blobSHA != fmt.Sprintf("blob-%d", g.version) {
		return "", github.ErrFileChanged
	}
	g.writes++
	g.version++
	g.content = string(content)
	g.messages = append(g.messages, message)
	return fmt.Sprintf("c%d", g.version), nil
}

// flags is the file's flags, decoded.
func (g *gitopsRepo) flags(t *testing.T) map[string]map[string]any {
	t.Helper()
	d, err := parseDocument([]byte(g.content))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for k := range d.flags {
		out[k], _ = d.get(k)
	}
	return out
}

// edit changes the file as another person would: through the same blob rules.
func (g *gitopsRepo) edit(t *testing.T, key string, def map[string]any) {
	t.Helper()
	d, err := parseDocument([]byte(g.content))
	if err != nil {
		t.Fatal(err)
	}
	d.set(key, def)
	out, err := d.render()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.WriteFile(t.Context(), "misarescu/Goodreads-CD", flagsPath, "main", out, fmt.Sprintf("blob-%d", g.version), "by hand"); err != nil {
		t.Fatal(err)
	}
}

func request(evaluateURL string, flags ...string) drivers.Request {
	cfg := strings.Replace(goodConfig, "http://flagd.staging.svc:8016/ofrep/v1", evaluateURL, 1)
	cfg = strings.Replace(cfg, "apps/goodreads/staging/flags.json", flagsPath, 1)
	return drivers.Request{
		Stage:      drivers.Stage{Name: "rollout", Config: json.RawMessage(cfg)},
		Subject:    drivers.Subject{Repo: "misarescu/Goodreads-Clone", SHA: "1234567890abcdef1234567890abcdef12345678", ReleaseID: uuid.New(), Flags: flags},
		Deployment: drivers.Deployment{ID: uuid.New(), State: drivers.EmptyState},
	}
}

func decodeState(t *testing.T, s drivers.State) state {
	t.Helper()
	var st state
	if err := json.Unmarshal(s, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func newDriver(g *gitopsRepo) drivers.Driver { return drivers.Checked(New(g, nil)) }

func TestCapabilities(t *testing.T) {
	want := drivers.Capabilities{Rollback: true, Progressive: true, Health: true}
	if got := New(nil, nil).Capabilities(); got != want || New(nil, nil).Name() != "flagd" {
		t.Errorf("capabilities = %+v, want %+v", got, want)
	}
}

// M13, D160: a release's flags are published off, promoted a step at a time,
// and rolled back to what the file held, each change one commit that leaves the
// file's other flags and keys alone.
func TestPublishPromoteRollback(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	d := newDriver(g)
	r := request("http://x/ofrep/v1", "new-ui", "beta-search")
	id := r.Deployment.ID.String()

	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	st := decodeState(t, s)
	if g.writes != 1 || st.Commit != "c1" || len(st.Flags) != 2 || st.Flags["new-ui"].Revision != id+"/off" || len(st.Flags["new-ui"].Previous) != 0 {
		t.Errorf("state = %s after %d writes", s, g.writes)
	}
	flags := g.flags(t)
	if len(flags) != 3 || revisionOf(flags["new-ui"]) != id+"/off" || flags["new-ui"]["defaultVariant"] != "off" || flags["dark-mode"]["defaultVariant"] != "on" {
		t.Errorf("file after publish:\n%s", g.content)
	}
	if !strings.Contains(g.content, `"$schema"`) {
		t.Errorf("the file lost a top-level key:\n%s", g.content)
	}
	for _, want := range []string{"Add new-ui, beta-search to rollout, off", r.Subject.ReleaseID.String(), "Frankie-Deployment: " + id} {
		if !strings.Contains(g.messages[0], want) {
			t.Errorf("commit message lacks %q:\n%s", want, g.messages[0])
		}
	}

	// Publishing again with the state changes nothing.
	r.Deployment.State = s
	if again, err := d.Publish(t.Context(), r); err != nil || g.writes != 1 || decodeState(t, again).Commit != "c1" {
		t.Errorf("republish = %s, %v, %d writes", again, err, g.writes)
	}

	s, err = d.Promote(t.Context(), r, drivers.RolloutStep{Name: "internal", Flag: "new-ui"})
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s
	st = decodeState(t, s)
	if g.writes != 2 || st.Flags["new-ui"].Revision != id+"/internal" || st.Flags["beta-search"].Revision != id+"/off" {
		t.Errorf("state after promote = %s, %d writes", s, g.writes)
	}
	if flags := g.flags(t); revisionOf(flags["new-ui"]) != id+"/internal" || flags["new-ui"]["targeting"] == nil || revisionOf(flags["beta-search"]) != id+"/off" {
		t.Errorf("file after promote:\n%s", g.content)
	}
	if !strings.Contains(g.messages[1], "Flag new-ui on rollout: internal") {
		t.Errorf("promote message:\n%s", g.messages[1])
	}

	// Promoting to where the flag is does not commit again.
	if again, err := d.Promote(t.Context(), r, drivers.RolloutStep{Name: "internal", Flag: "new-ui"}); err != nil || g.writes != 2 || string(again) != string(s) {
		t.Errorf("repeated promote = %s, %v, %d writes", again, err, g.writes)
	}

	s, err = d.Promote(t.Context(), r, drivers.RolloutStep{Name: "percentage", Percentage: 25, Flag: "new-ui"})
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s
	if st := decodeState(t, s); g.writes != 3 || st.Flags["new-ui"].Revision != id+"/percentage-25" {
		t.Errorf("state after the percentage step = %s, %d writes", s, g.writes)
	}

	s, err = d.Rollback(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s
	if flags := g.flags(t); len(flags) != 1 || flags["dark-mode"] == nil {
		t.Errorf("file after rollback, want only dark-mode:\n%s", g.content)
	}
	if st := decodeState(t, s); g.writes != 4 || !st.Flags["new-ui"].Absent || st.Flags["new-ui"].Revision != "" {
		t.Errorf("state after rollback = %s, %d writes", s, g.writes)
	}
	if !strings.Contains(g.messages[3], "Roll back beta-search, new-ui on rollout") {
		t.Errorf("rollback message:\n%s", g.messages[3])
	}
	// Rolling back again changes nothing.
	if _, err := d.Rollback(t.Context(), r); err != nil || g.writes != 4 {
		t.Errorf("second rollback = %v, %d writes", err, g.writes)
	}
}

// A release that introduces no flags changes nothing and reads nothing.
func TestPublishWithoutFlags(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	r := request("http://x/ofrep/v1")
	s, err := newDriver(g).Publish(t.Context(), r)
	if err != nil || g.reads != 0 || g.writes != 0 || len(decodeState(t, s).Flags) != 0 {
		t.Errorf("publish = %s, %v, %d reads, %d writes", s, err, g.reads, g.writes)
	}
}

// A flag the file has already is left as it is, and one this deployment added
// before its state was lost is found by its revision.
func TestPublishExistingFlags(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	d := newDriver(g)
	r := request("http://x/ofrep/v1", "dark-mode", "new-ui")
	first, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	st := decodeState(t, first)
	if _, ok := st.Flags["dark-mode"]; ok || g.writes != 1 {
		t.Errorf("an existing flag was recorded or changed: %s, %d writes", first, g.writes)
	}
	if g.flags(t)["dark-mode"]["defaultVariant"] != "on" {
		t.Errorf("the existing flag changed:\n%s", g.content)
	}

	// The same request again, with no state: new-ui carries this deployment's
	// off revision, so it is ours and nothing is committed.
	again, err := d.Publish(t.Context(), r)
	if err != nil || g.writes != 1 {
		t.Fatalf("retry = %s, %v, %d writes", again, err, g.writes)
	}
	if got := decodeState(t, again); got.Flags["new-ui"].Revision != r.Deployment.ID.String()+"/off" || len(got.Flags["new-ui"].Previous) != 0 || len(got.Flags) != 1 {
		t.Errorf("retried state = %s", again)
	}
}

// A promote retried after its state was lost finds the flag already moved, and
// a rollback then restores off.
func TestPromoteRetryWithLostState(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	d := newDriver(g)
	r := request("http://x/ofrep/v1", "new-ui")
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Promote(t.Context(), drivers.Request{Stage: r.Stage, Subject: r.Subject, Deployment: drivers.Deployment{ID: r.Deployment.ID, State: s}},
		drivers.RolloutStep{Name: "internal", Flag: "new-ui"}); err != nil {
		t.Fatal(err)
	}
	writes := g.writes
	// Retry from the state that Publish returned, as if Promote's was lost.
	r.Deployment.State = s
	retried, err := d.Promote(t.Context(), r, drivers.RolloutStep{Name: "internal", Flag: "new-ui"})
	if err != nil || g.writes != writes {
		t.Fatalf("retry = %v, %d writes", err, g.writes-writes)
	}
	if st := decodeState(t, retried); st.Flags["new-ui"].Revision != r.Deployment.ID.String()+"/internal" {
		t.Errorf("state = %s", retried)
	}

	// With no state at all, the earlier definition is unknown and off is restored.
	r.Deployment.State = drivers.EmptyState
	lost, err := d.Promote(t.Context(), r, drivers.RolloutStep{Name: "internal", Flag: "new-ui"})
	if err != nil || g.writes != writes {
		t.Fatalf("retry without state = %v, %d writes", err, g.writes-writes)
	}
	r.Deployment.State = lost
	if _, err := d.Rollback(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if def := g.flags(t)["new-ui"]; def == nil || def["targeting"] != nil || def["defaultVariant"] != "off" {
		t.Errorf("flag after the rollback = %v, want off", def)
	}
}

// A flag the file had is put back as it was, not removed.
func TestRollbackRestoresWhatWasThere(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	d := newDriver(g)
	r := request("http://x/ofrep/v1")
	before := g.flags(t)["dark-mode"]
	r.Subject.Flags = nil
	s, err := d.Promote(t.Context(), r, drivers.RolloutStep{Name: "full", Flag: "dark-mode"})
	if err != nil {
		t.Fatal(err)
	}
	if def := g.flags(t)["dark-mode"]; revisionOf(def) != r.Deployment.ID.String()+"/full" {
		t.Fatalf("flag after promote = %v", def)
	}
	r.Deployment.State = s
	if _, err := d.Rollback(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if got := g.flags(t)["dark-mode"]; !same(got, before) {
		t.Errorf("flag after rollback = %v, want %v", got, before)
	}
}

// A flag changed since the deployment is not rolled back, and nothing is
// written for the others either.
func TestRollbackRefusesAFlagThatMovedOn(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	d := newDriver(g)
	r := request("http://x/ofrep/v1", "new-ui", "beta-search")
	s, err := d.Publish(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Deployment.State = s
	g.edit(t, "beta-search", map[string]any{"state": "ENABLED", "defaultVariant": "on", "variants": map[string]any{"on": true, "off": false},
		"metadata": map[string]any{metadataKey: "other-deployment/full"}})
	writes := g.writes
	if _, err := d.Rollback(t.Context(), r); !errors.Is(err, ErrMovedOn) || !strings.Contains(err.Error(), "beta-search") || strings.Contains(err.Error(), "new-ui") || g.writes != writes {
		t.Errorf("Rollback = %v after %d more writes, want ErrMovedOn naming only beta-search", err, g.writes-writes)
	}
}

// A concurrent change to the file is refused, not overwritten.
func TestPublishRefusesAConcurrentChange(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	g.afterRead = func(g *gitopsRepo) {
		g.edit(t, "someone-elses", map[string]any{"state": "ENABLED", "defaultVariant": "on", "variants": map[string]any{"on": true}})
	}
	_, err := newDriver(g).Publish(t.Context(), request("http://x/ofrep/v1", "new-ui"))
	if !errors.Is(err, github.ErrFileChanged) {
		t.Fatalf("Publish = %v, want ErrFileChanged", err)
	}
	if flags := g.flags(t); flags["someone-elses"] == nil || flags["new-ui"] != nil {
		t.Errorf("file after the refused write:\n%s", g.content)
	}
	// The retry reads the file again and succeeds.
	if _, err := newDriver(g).Publish(t.Context(), request("http://x/ofrep/v1", "new-ui")); err != nil {
		t.Errorf("retry = %v", err)
	}
}

func TestPromoteRejects(t *testing.T) {
	tests := []struct {
		name string
		step drivers.RolloutStep
		want error
	}{
		{"no flag", drivers.RolloutStep{Name: "internal"}, drivers.ErrInvalidRequest},
		{"unknown step", drivers.RolloutStep{Name: "half", Percentage: 50, Flag: "dark-mode"}, drivers.ErrInvalidRequest},
		{"percentage out of range", drivers.RolloutStep{Name: "percentage", Percentage: 100, Flag: "dark-mode"}, drivers.ErrInvalidRequest},
		{"a flag the file lacks", drivers.RolloutStep{Name: "full", Flag: "new-ui"}, drivers.ErrInvalidRequest},
		{"a bad key", drivers.RolloutStep{Name: "full", Flag: "Dark Mode"}, drivers.ErrInvalidRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newGitopsRepo(initialFlags)
			if _, err := newDriver(g).Promote(t.Context(), request("http://x/ofrep/v1"), tt.step); !errors.Is(err, tt.want) || g.writes != 0 {
				t.Errorf("Promote = %v, %d writes, want %v", err, g.writes, tt.want)
			}
		})
	}

	// A step for an audience the config has no rule for.
	g := newGitopsRepo(initialFlags)
	r := request("http://x/ofrep/v1")
	r.Stage.Config = json.RawMessage(`{"repo":"misarescu/Goodreads-CD","path":"` + flagsPath + `","evaluateURL":"http://x/ofrep/v1"}`)
	if _, err := newDriver(g).Promote(t.Context(), r, drivers.RolloutStep{Name: "internal", Flag: "dark-mode"}); !errors.Is(err, drivers.ErrInvalidConfig) || g.writes != 0 {
		t.Errorf("Promote without the rule = %v, %d writes", err, g.writes)
	}
}

func TestFileProblems(t *testing.T) {
	r := request("http://x/ofrep/v1", "new-ui")
	for name, g := range map[string]*gitopsRepo{"not json": newGitopsRepo("flags:"), "flags a list": newGitopsRepo(`{"flags":[]}`)} {
		if _, err := newDriver(g).Publish(t.Context(), r); !errors.Is(err, drivers.ErrInvalidConfig) {
			t.Errorf("%s: Publish = %v, want ErrInvalidConfig", name, err)
		}
	}
	missing := r
	missing.Stage.Config = json.RawMessage(strings.Replace(string(r.Stage.Config), "flags.json", "other.json", 1))
	if _, err := newDriver(newGitopsRepo(initialFlags)).Publish(t.Context(), missing); !errors.Is(err, drivers.ErrInvalidConfig) || !strings.Contains(err.Error(), "no apps/goodreads/staging/other.json") {
		t.Errorf("missing file = %v", err)
	}
	bad := r
	bad.Deployment.State = json.RawMessage(`{"flags":[]}`)
	if _, err := newDriver(newGitopsRepo(initialFlags)).Publish(t.Context(), bad); !errors.Is(err, drivers.ErrInvalidRequest) {
		t.Errorf("bad state = %v", err)
	}
}

// The state records only flags the deployment changed, sorted by key.
func TestStateKeys(t *testing.T) {
	g := newGitopsRepo(initialFlags)
	s, err := newDriver(g).Publish(t.Context(), request("http://x/ofrep/v1", "b-flag", "a-flag"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range decodeState(t, s).Flags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"a-flag", "b-flag"}) {
		t.Errorf("keys = %v", keys)
	}
}
