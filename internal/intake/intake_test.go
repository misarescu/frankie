package intake

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// fakeSource is a tracker of scope "O/R" serving labeled issues, sub-issues and
// blockers by issue number. Get answers from getter when it is set, else every
// issue is open.
type fakeSource struct {
	trackertest.Base
	issues    []domain.ExternalIssue
	subs      map[int][]domain.ExternalIssue
	blockedBy map[int][]domain.ExternalIssue
	err       error
	relErr    error
	getter    *fakeWriter
	// kind is what Kind reports, github when empty; query is the last List's.
	kind  tracker.Kind
	query tracker.Query
}

func (f *fakeSource) Kind() tracker.Kind {
	if f.kind == "" {
		return tracker.KindGitHub
	}
	return f.kind
}

func (f *fakeSource) Scope() string { return "O/R" } // compared without case (D60)

func (f *fakeSource) List(_ context.Context, q tracker.Query) ([]domain.ExternalIssue, error) {
	f.query = q
	return f.issues, f.err
}

func (f *fakeSource) Children(_ context.Context, parent domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	return f.subs[parent.Number], f.relErr
}

func (f *fakeSource) BlockedBy(_ context.Context, issue domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	return f.blockedBy[issue.Number], f.relErr
}

func (f *fakeSource) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	if f.getter != nil {
		return f.getter.Get(ctx, ref)
	}
	return domain.ExternalIssue{Ref: ref, Open: true}, nil
}

// resolver gives every project the fake source.
func (f *fakeSource) resolver() tracker.Resolver { return trackertest.Resolver{Tracker: f} }

func TestPollTakesInLabeledIssuesOnce(t *testing.T) {
	s := storetest.New(t)
	p, err := s.CreateProject(t.Context(), "misarescu/Goodreads-Clone", "gc")
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{issues: []domain.ExternalIssue{{Number: 3, Title: "Add search", Body: "Users can search from `web/src/Search.tsx`.", Open: true,
		Ref: "https://github.com/misarescu/Goodreads-Clone/issues/3", Scope: "misarescu/Goodreads-Clone", Author: "mi", Labels: []string{"factory"}}}}
	in := &Intake{Store: s, Trackers: src.resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "misarescu/Goodreads-Clone", BaseBranch: "main"}}}

	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	is, err := s.GetIssueBySourceRef(t.Context(), p.ID, src.issues[0].Ref)
	if err != nil || is.Key != "gc-1" || is.Status != domain.IssueDraft || is.CreatedBy != "github:mi" || is.Spec != src.issues[0].Body {
		t.Fatalf("issue = %+v, %v", is, err)
	}
	// D63: paths the text names become file hints.
	if len(is.FileHints) != 1 || is.FileHints[0] != "web/src/Search.tsx" {
		t.Errorf("file hints = %q", is.FileHints)
	}
	// D62: intake starts nothing; the scheduler starts what someone asked for.
	if is.StartRequestedAt != nil {
		t.Errorf("intake asked to start %s", is.Key)
	}

	// A second poll never creates a second issue.
	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next, _ := s.CreateIssue(t.Context(), store.NewIssue{ProjectID: p.ID, Type: domain.IssueTask, Title: "x", CreatedBy: "t"}); next.Key != "gc-2" {
		t.Errorf("a duplicate issue was created: next key %s", next.Key)
	}
}

func TestPollReportsSourceErrors(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	in := &Intake{Store: s, Trackers: (&fakeSource{err: errors.New("401 bad credentials")}).resolver(),
		Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Projects: []Project{{ID: p.ID, Repo: "o/r"}}}
	if err := in.Poll(t.Context()); err == nil || !strings.Contains(err.Error(), "bad credentials") {
		t.Errorf("err = %v", err)
	}
}

func ext(n int, labels ...string) domain.ExternalIssue {
	return domain.ExternalIssue{Ref: "https://github.com/o/r/issues/" + strconv.Itoa(n), Scope: "o/r", Number: n,
		Title: "issue " + strconv.Itoa(n), Author: "mi", Labels: labels, Open: true}
}

// D60: a labeled epic brings its sub-issues and their blockers, all drafts (D64)
// and none started.
func TestPollSyncsTree(t *testing.T) {
	s := storetest.New(t)
	p, err := s.CreateProject(t.Context(), "o/r", "or")
	if err != nil {
		t.Fatal(err)
	}
	epic := ext(1, "factory", "epic")
	epic.SubIssues = 2
	api, ui := ext(2), ext(3)
	ui.OpenBlockers = 1
	solo := ext(4, "factory")
	solo.UpdatedAt = time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)
	src := &fakeSource{issues: []domain.ExternalIssue{epic, solo},
		subs: map[int][]domain.ExternalIssue{1: {api, ui}}, blockedBy: map[int][]domain.ExternalIssue{3: {api}}}
	in := &Intake{Store: s, Trackers: src.resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main"}}}
	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}

	get := func(e domain.ExternalIssue) domain.Issue {
		is, err := s.GetIssueBySourceRef(t.Context(), p.ID, e.Ref)
		if err != nil {
			t.Fatalf("issue #%d not synced: %v", e.Number, err)
		}
		return is
	}
	e, a, u, o := get(epic), get(api), get(ui), get(solo)
	if e.Type != domain.IssueEpic {
		t.Errorf("epic type = %s", e.Type)
	}
	// D153: a draft keeps the source's updated_at, the precondition of an in-page edit.
	if o.SourceUpdatedAt == nil || !o.SourceUpdatedAt.Equal(solo.UpdatedAt) {
		t.Errorf("source_updated_at = %v, want %v", o.SourceUpdatedAt, solo.UpdatedAt)
	}
	if a.ParentID == nil || *a.ParentID != e.ID || u.ParentID == nil || *u.ParentID != e.ID {
		t.Errorf("sub-issue parents = %v, %v; want the epic", a.ParentID, u.ParentID)
	}
	for _, is := range []domain.Issue{e, a, u, o} {
		if is.Status != domain.IssueDraft || is.StartRequestedAt != nil {
			t.Errorf("%s = %s, requested %v; want a draft, not requested", is.Key, is.Status, is.StartRequestedAt)
		}
	}
	deps, err := s.ListIssueDependencies(t.Context(), u.ID)
	if err != nil || len(deps) != 1 || deps[0].ID != a.ID {
		t.Errorf("ui deps = %v, %v; want api", deps, err)
	}
}

// A failed relation listing would make the source look like it dropped links,
// so the project's sync stops before it changes anything.
func TestPollStopsOnRelationErrors(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	epic := ext(1, "factory", "epic")
	epic.SubIssues = 1
	in := &Intake{Store: s, Trackers: (&fakeSource{issues: []domain.ExternalIssue{epic}, relErr: errors.New("502")}).resolver(),
		Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Projects: []Project{{ID: p.ID, Repo: "o/r"}}}
	if err := in.Poll(t.Context()); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.GetIssueBySourceRef(t.Context(), p.ID, epic.Ref); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("epic synced despite the error: %v", err)
	}
}

// fakeConfig serves .factory/config.yaml, or fails.
type fakeConfig struct {
	raw   string
	found bool
	err   error
	asked []string
}

func (f *fakeConfig) FileAt(_ context.Context, repo, path, ref string) ([]byte, bool, error) {
	f.asked = append(f.asked, repo+":"+path+"@"+ref)
	return []byte(f.raw), f.found, f.err
}

// D64: intake copies specApproval from the repo's config into the project; a
// config it cannot read or parse leaves the setting as it was.
func TestPollSyncsProjectConfig(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	cfg := &fakeConfig{raw: "specApproval: required\n", found: true}
	in := &Intake{Store: s, Trackers: (&fakeSource{}).resolver(), Config: cfg, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "trunk"}}}
	required := func() bool {
		t.Helper()
		if err := in.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetProject(t.Context(), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.SpecApproval
	}
	if !required() {
		t.Fatal("specApproval: required not synced")
	}
	if cfg.asked[0] != "o/r:.factory/config.yaml@trunk" {
		t.Errorf("read %v", cfg.asked)
	}
	for name, c := range map[string]*fakeConfig{
		"unreadable": {err: errors.New("502")},
		"invalid":    {raw: "specApproval: always\n", found: true},
	} {
		in.Config = c
		if !required() {
			t.Errorf("%s config changed the setting", name)
		}
	}
	in.Config = &fakeConfig{found: false} // no config file: the default, off
	if required() {
		t.Error("a repo without config still requires approval")
	}
}

// M21 (D273): intake copies planApproval into the project; the default, and a
// config it cannot parse, keep plans waiting for a person.
func TestPollSyncsPlanApproval(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	cfg := &fakeConfig{raw: "planApproval: auto\n", found: true}
	in := &Intake{Store: s, Trackers: (&fakeSource{}).resolver(), Config: cfg, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "trunk"}}}
	auto := func() bool {
		t.Helper()
		if err := in.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetProject(t.Context(), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.AutoPlans
	}
	if !auto() {
		t.Fatal("planApproval: auto not synced")
	}
	in.Config = &fakeConfig{raw: "planApproval: sometimes\n", found: true}
	if !auto() {
		t.Error("an invalid config changed the setting")
	}
	in.Config = &fakeConfig{found: false}
	if auto() {
		t.Error("a repo without config writes plans without approval")
	}
}

// M21 (D270): intake copies triage into the project; a repo without the
// setting, and a config it cannot parse, leave triage off or as it was.
func TestPollSyncsTriageMode(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	in := &Intake{Store: s, Trackers: (&fakeSource{}).resolver(), Config: &fakeConfig{raw: "triage: confirm\n", found: true}, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "trunk"}}}
	mode := func() string {
		t.Helper()
		if err := in.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetProject(t.Context(), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.TriageMode
	}
	if got := mode(); got != "confirm" {
		t.Fatalf("triage: confirm synced as %q", got)
	}
	in.Config = &fakeConfig{raw: "triage: sometimes\n", found: true}
	if got := mode(); got != "confirm" {
		t.Errorf("an invalid config changed the setting to %q", got)
	}
	in.Config = &fakeConfig{found: false}
	if got := mode(); got != "off" {
		t.Errorf("a repo without config has triage %q, want off", got)
	}
}

// repoSource serves each repo's labeled issues; a test changes them while Run polls.
type repoSource struct {
	mu     sync.Mutex
	issues map[string][]domain.ExternalIssue
	repos  map[uuid.UUID]string
}

func (r *repoSource) add(repo string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues[repo] = append(r.issues[repo], domain.ExternalIssue{Number: n, Title: "issue " + strconv.Itoa(n), Open: true, Author: "mi",
		Ref: "https://github.com/" + repo + "/issues/" + strconv.Itoa(n), Scope: repo, Labels: []string{"factory"}})
}

// repoSource is also the resolver: each project's tracker is the repo it was
// registered with.
func newRepoSource(projects ...domain.Project) *repoSource {
	r := &repoSource{issues: map[string][]domain.ExternalIssue{}, repos: map[uuid.UUID]string{}}
	for _, p := range projects {
		r.repos[p.ID] = p.Name
	}
	return r
}

func (r *repoSource) ForProject(_ context.Context, id uuid.UUID) (tracker.Tracker, error) {
	return &repoTracker{Base: trackertest.Base{ScopeName: r.repos[id]}, src: r}, nil
}

type repoTracker struct {
	trackertest.Base
	src *repoSource
}

func (t *repoTracker) List(context.Context, tracker.Query) ([]domain.ExternalIssue, error) {
	t.src.mu.Lock()
	defer t.src.mu.Unlock()
	return slices.Clone(t.src.issues[t.ScopeName]), nil
}

func (t *repoTracker) Get(_ context.Context, ref string) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{Ref: ref, Open: true}, nil
}

// hasIssue reports whether the project has taken in the issue with the number.
func hasIssue(s *store.Store, p domain.Project, repo string, n int) bool {
	_, err := s.GetIssueBySourceRef(context.Background(), p.ID, "https://github.com/"+repo+"/issues/"+strconv.Itoa(n))
	return err == nil
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// D152, D155: an issue hint syncs the hinted project at once, long before the
// poll interval, and leaves the other projects to the poll.
func TestRunSyncsTheHintedProjectBeforeTheInterval(t *testing.T) {
	s := storetest.New(t)
	a, err := s.CreateProject(t.Context(), "acme/a", "aa")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateProject(t.Context(), "acme/b", "bb")
	if err != nil {
		t.Fatal(err)
	}
	src := newRepoSource(a, b)
	src.add("acme/a", 1)
	src.add("acme/b", 1)
	bus := hints.NewBus()
	in := &Intake{Store: s, Trackers: src, Label: "factory", Interval: time.Hour, Hints: bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: a.ID, Repo: "acme/a", BaseBranch: "main"}, {ID: b.ID, Repo: "acme/b", BaseBranch: "main"}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go in.Run(ctx)
	eventually(t, "the first poll", func() bool { return hasIssue(s, a, "acme/a", 1) && hasIssue(s, b, "acme/b", 1) })

	src.add("acme/a", 2)
	src.add("acme/b", 2)
	bus.Publish(domain.ProviderHint{Repo: "Acme/A", Kind: domain.HintIssue, Number: 2})
	eventually(t, "the hinted project to sync", func() bool { return hasIssue(s, a, "acme/a", 2) })
	time.Sleep(200 * time.Millisecond)
	if hasIssue(s, b, "acme/b", 2) {
		t.Error("a hint for acme/a synced acme/b too")
	}

	// A hint for another kind of change does not wake intake.
	src.add("acme/a", 3)
	bus.Publish(domain.ProviderHint{Repo: "acme/a", Kind: domain.HintCI, SHA: "abc"})
	time.Sleep(200 * time.Millisecond)
	if hasIssue(s, a, "acme/a", 3) {
		t.Error("a CI hint woke intake")
	}
}

// M19, D238: a tracker's hint names the connection and scope, and syncs the
// projects that take their issues from it and no others.
func TestRunSyncsTheProjectOfAHintedTrackerScope(t *testing.T) {
	ctx := t.Context()
	s := storetest.New(t)
	conn, err := s.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "jira", Kind: "jira", AuthType: "token", SealedCredential: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "jira2", Kind: "jira", AuthType: "token", SealedCredential: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name, prefix string, c store.TrackerConnectionRecord, scope string) domain.Project {
		p, err := s.CreateProject(ctx, name, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetProjectTracker(ctx, p.ID, store.ProjectTracker{ConnectionID: &c.ID, Scope: scope}, "test"); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := mk("acme/a", "aa", conn, "FS"), mk("acme/b", "bb", conn, "OPS")
	c := mk("acme/c", "cc", other, "FS") // the same key on another connection
	src := newRepoSource(a, b, c)
	for _, r := range []string{"acme/a", "acme/b", "acme/c"} {
		src.add(r, 1)
	}
	bus := hints.NewBus()
	in := &Intake{Store: s, Trackers: src, Label: "factory", Interval: time.Hour, Hints: bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: a.ID, Repo: "acme/a", BaseBranch: "main"}, {ID: b.ID, Repo: "acme/b", BaseBranch: "main"}, {ID: c.ID, Repo: "acme/c", BaseBranch: "main"}}}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go in.Run(runCtx)
	eventually(t, "the first poll", func() bool {
		return hasIssue(s, a, "acme/a", 1) && hasIssue(s, b, "acme/b", 1) && hasIssue(s, c, "acme/c", 1)
	})

	for _, r := range []string{"acme/a", "acme/b", "acme/c"} {
		src.add(r, 2)
	}
	bus.Publish(domain.ProviderHint{Kind: domain.HintIssue, TrackerConnection: conn.ID.String(), Scope: "fs"})
	eventually(t, "the project of the hinted scope to sync", func() bool { return hasIssue(s, a, "acme/a", 2) })
	time.Sleep(200 * time.Millisecond)
	if hasIssue(s, b, "acme/b", 2) || hasIssue(s, c, "acme/c", 2) {
		t.Error("a hint for FS on one connection synced another scope or another connection's project")
	}
}

// D155: a provider's issue list can lag its webhook by seconds, so a hint
// syncs the hinted project once more shortly after, which takes in an issue
// the first sync did not see yet.
func TestRunSyncsAgainAfterAHintWhenTheListLags(t *testing.T) {
	s := storetest.New(t)
	a, err := s.CreateProject(t.Context(), "acme/a", "aa")
	if err != nil {
		t.Fatal(err)
	}
	src := newRepoSource(a)
	src.add("acme/a", 1)
	bus := hints.NewBus()
	in := &Intake{Store: s, Trackers: src, Label: "factory", Interval: time.Hour, HintRecheck: 300 * time.Millisecond, Hints: bus,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Projects: []Project{{ID: a.ID, Repo: "acme/a", BaseBranch: "main"}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go in.Run(ctx)
	eventually(t, "the first poll", func() bool { return hasIssue(s, a, "acme/a", 1) })

	bus.Publish(domain.ProviderHint{Repo: "acme/a", Kind: domain.HintIssue, Number: 2})
	time.Sleep(100 * time.Millisecond) // the sync on the hint ran before the list showed issue 2
	src.add("acme/a", 2)
	eventually(t, "the recheck to take in the lagging issue", func() bool { return hasIssue(s, a, "acme/a", 2) })
}

// D152: polling still works with no hints.
func TestRunPollsWithoutHints(t *testing.T) {
	s := storetest.New(t)
	p, err := s.CreateProject(t.Context(), "acme/a", "aa")
	if err != nil {
		t.Fatal(err)
	}
	src := newRepoSource(p)
	src.add("acme/a", 1)
	in := &Intake{Store: s, Trackers: src, Label: "factory", Interval: 50 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "acme/a", BaseBranch: "main"}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go in.Run(ctx)
	eventually(t, "the first poll", func() bool { return hasIssue(s, p, "acme/a", 1) })
	src.add("acme/a", 2)
	eventually(t, "the next poll", func() bool { return hasIssue(s, p, "acme/a", 2) })
}

// D159: intake copies flags.enabled from the repo's config into the project, and
// reads each draft's flag from the first `Flag: <key>` line of the provider's body.
func TestPollSyncsFlags(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	issue := func(n int, body string) domain.ExternalIssue {
		return domain.ExternalIssue{Number: n, Title: "issue " + strconv.Itoa(n), Body: body, Open: true, Author: "mi",
			Ref: "https://github.com/o/r/issues/" + strconv.Itoa(n), Scope: "o/r", Labels: []string{"factory"}}
	}
	src := &fakeSource{issues: []domain.ExternalIssue{issue(1, "Flag: new-ui\n\nRedesign."), issue(2, "No flag here.")}}
	cfg := &fakeConfig{raw: "flags:\n  enabled: true\n", found: true}
	in := &Intake{Store: s, Trackers: src.resolver(), Config: cfg, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main"}}}
	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProject(t.Context(), p.ID); !got.FlagsEnabled {
		t.Error("flags.enabled: true not synced")
	}
	for ref, want := range map[string]string{src.issues[0].Ref: "new-ui", src.issues[1].Ref: ""} {
		if is, err := s.GetIssueBySourceRef(t.Context(), p.ID, ref); err != nil || is.FlagName != want {
			t.Errorf("%s: flag = %q, %v; want %q", ref, is.FlagName, err, want)
		}
	}

	in.Config = &fakeConfig{found: false}
	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProject(t.Context(), p.ID); got.FlagsEnabled {
		t.Error("a repo without config still has flags on")
	}
}

// byProject gives each project its own tracker, and fails for one it does not know.
type byProject map[uuid.UUID]tracker.Tracker

func (b byProject) ForProject(_ context.Context, id uuid.UUID) (tracker.Tracker, error) {
	if t, ok := b[id]; ok {
		return t, nil
	}
	return nil, errors.New("the tracker connection needs to be authorized again")
}

// D213 (5), D231: a project that takes its issues from a tracker connection is
// listed with the project's filter, its issues keep the tracker's numbers as
// keys and carry the tracker's name as their author.
func TestPollTrackerProject(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	p, _ := s.CreateProject(ctx, "frankie-linear", "fl")
	conn, err := s.CreateTrackerConnection(ctx, store.NewTrackerConnection{Name: "lin", Kind: "linear", AuthType: "token", SealedCredential: []byte("x"), CreatedBy: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectTracker(ctx, p.ID, store.ProjectTracker{ConnectionID: &conn.ID, Scope: "FL", Filter: `{"labels":{"name":{"eq":"factory"}}}`}, "ana"); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{kind: tracker.KindLinear, issues: []domain.ExternalIssue{
		{Ref: "linear:a1", Scope: "FL", Number: 12, Key: "FL-12", Title: "Add search", Author: "ana", Open: true},
	}}
	src.Caps = tracker.Capabilities{OwnKeys: true, Filter: true}
	in := &Intake{Store: s, Trackers: src.resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main", Provider: domain.GitProviderGitHub}}}
	if err := in.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if src.query.Filter != `{"labels":{"name":{"eq":"factory"}}}` || src.query.Label != "factory" {
		t.Errorf("query = %+v, want the project's filter and the intake label", src.query)
	}
	is, err := s.GetIssueBySourceRef(ctx, p.ID, "linear:a1")
	if err != nil {
		t.Fatal(err)
	}
	if is.Key != "fl-12" || is.Number != 12 || is.CreatedBy != "linear:ana" {
		t.Errorf("issue = key %s number %d by %s; want fl-12, 12, linear:ana", is.Key, is.Number, is.CreatedBy)
	}

	// A git host keeps Frankie's own numbers whatever the issue's number is.
	gh, _ := s.CreateProject(ctx, "o/r", "gh")
	hostSrc := &fakeSource{issues: []domain.ExternalIssue{ext(40)}}
	in2 := &Intake{Store: s, Trackers: hostSrc.resolver(), Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: gh.ID, Repo: "o/r"}}}
	if err := in2.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetIssueBySourceRef(ctx, gh.ID, ext(40).Ref); got.Key != "gh-1" {
		t.Errorf("git host issue key = %s, want gh-1", got.Key)
	}
}

// A project whose tracker cannot be reached does not stop the others.
func TestPollContinuesPastAProjectWhoseTrackerFails(t *testing.T) {
	s := storetest.New(t)
	ctx := t.Context()
	broken, _ := s.CreateProject(ctx, "broken", "bk")
	healthy, _ := s.CreateProject(ctx, "healthy", "hl")
	src := &fakeSource{issues: []domain.ExternalIssue{ext(1)}}
	in := &Intake{Store: s, Trackers: byProject{healthy.ID: src}, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: broken.ID, Repo: "a/b"}, {ID: healthy.ID, Repo: "o/r"}}}
	err := in.Poll(ctx)
	if err == nil || !strings.Contains(err.Error(), "authorized again") {
		t.Fatalf("err = %v, want the broken project's reason", err)
	}
	if _, err := s.GetIssueBySourceRef(ctx, healthy.ID, ext(1).Ref); err != nil {
		t.Errorf("the healthy project was not synced: %v", err)
	}
}

// D233 (3): intake keeps the status names the repo's config gives the tracker.
func TestPollSyncsTrackerStatuses(t *testing.T) {
	s := storetest.New(t)
	p, _ := s.CreateProject(t.Context(), "o/r", "or")
	cfg := &fakeConfig{raw: "tracker:\n  statuses:\n    start: In Review\n", found: true}
	in := &Intake{Store: s, Trackers: (&fakeSource{}).resolver(), Config: cfg, Label: "factory", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Projects: []Project{{ID: p.ID, Repo: "o/r", BaseBranch: "main"}}}
	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProjectTracker(t.Context(), p.ID); got.Statuses["start"] != "In Review" {
		t.Errorf("statuses = %v, want start In Review", got.Statuses)
	}
	cfg.raw = ""
	if err := in.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProjectTracker(t.Context(), p.ID); len(got.Statuses) != 0 {
		t.Errorf("statuses after the config dropped them = %v", got.Statuses)
	}
}
