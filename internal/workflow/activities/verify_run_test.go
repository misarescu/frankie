package activities

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/images"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/store/storetest"
)

const verifyConfig = `verify:
  targets:
    - name: staging
      url: https://stage.example.com
      budgetUSD: 2
    - name: prod
      url: https://example.com
`

const verifyReadme = "# Goodreads\n\nSign in with `VERIFY_USER` and `VERIFY_PASSWORD`.\n"

const verifyVerifierImage = "ghcr.io/misarescu/frankie-verifier:sha-abc"

// verifyFx is a project with one repository whose map is in the fake repo, a
// credentials box, and a Verify run of its staging target.
type verifyFx struct {
	a         *Activities
	st        *store.Store
	box       *secrets.Box
	projectID uuid.UUID
	files     map[string]string
}

// newVerifyFx makes the fixture; files are added to the repo's own (config,
// README and one feature file), and win over them.
func newVerifyFx(t *testing.T, files map[string]string) *verifyFx {
	t.Helper()
	st := storetest.New(t)
	ctx := t.Context()
	box, err := secrets.NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cred, err := box.Encrypt([]byte("ghp_token"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := st.CreateGitConnection(ctx, store.NewGitConnection{Name: "GH", Provider: domain.GitProviderGitHub, AuthType: domain.AuthTypeToken,
		BaseURL: "https://github.com", APIURL: "https://api.github.com", EncryptedCredential: cred})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateRepositoryWithProject(ctx, store.NewRepository{ConnectionID: conn.ID, FullName: "misarescu/Goodreads-Clone", BaseBranch: "main", ProjectKeyPrefix: "gc"})
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{
		config.ProjectConfigPath:                     verifyConfig,
		".factory/verify/README.md":                  verifyReadme,
		".factory/verify/features/books.md":          "# Books\n\n## Journey: search\n",
		".factory/verify/features/accounts.md":       "# Accounts\n",
		".factory/verify/features/notes.txt":         "not a feature file",
		"docs/.factory/verify/features/elsewhere.md": "not in the map",
	}
	for k, v := range files {
		all[k] = v
	}
	return &verifyFx{
		a:  &Activities{Store: st, GitHub: fakeRepo(t, all), Secrets: box, Log: quietLog(), Agent: AgentConfig{Model: "claude-sonnet", VerifierImage: verifyVerifierImage}},
		st: st, box: box, projectID: repo.Projects[0].ID, files: all,
	}
}

// credential stores a sealed credential of the staging target.
func (f *verifyFx) credential(t *testing.T, name, value string) {
	t.Helper()
	sealed, err := f.box.Encrypt([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.CreateVerifyCredential(t.Context(), store.NewVerifyCredential{ProjectID: f.projectID, Target: "staging", Name: name,
		SealedSecret: sealed, SecretHint: value[max(len(value)-4, 0):], By: "test"}); err != nil {
		t.Fatal(err)
	}
}

// newRun records a queued Verify run of the target.
func (f *verifyFx) newRun(t *testing.T, target string) store.VerifyRun {
	t.Helper()
	id := uuid.New()
	r, err := f.st.CreateVerifyRun(t.Context(), store.NewVerifyRun{ID: id, ProjectID: f.projectID, Target: target, Trigger: domain.VerifyTriggerOnDemand,
		BudgetUSD: 3, TemporalWorkflowID: VerifyRunWorkflowID(id), RequestedBy: "mihai"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *verifyFx) input(r store.VerifyRun) VerifyRunInput {
	return VerifyRunInput{VerifyRunID: r.ID.String(), ProjectID: r.ProjectID.String(), Target: r.Target, Trigger: r.Trigger}
}

// issue makes a merged issue of the fixture's project, for a release's changes.
func (f *verifyFx) issue(t *testing.T, title string) domain.Issue {
	t.Helper()
	is, err := f.st.CreateIssue(t.Context(), store.NewIssue{ProjectID: f.projectID, Type: domain.IssueTask, Title: title,
		Status: domain.IssueMerged, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// release makes a release of the fixture's project.
func (f *verifyFx) release(t *testing.T, sha string) domain.Release {
	t.Helper()
	rel, _, err := f.st.CreateRelease(t.Context(), store.NewRelease{ProjectID: f.projectID, Repo: "misarescu/Goodreads-Clone", SHA: sha})
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

func (f *verifyFx) prepare(in VerifyRunInput, a *Activities) (VerifySession, error) {
	v, err := activityEnv(a).ExecuteActivity(a.PrepareVerifySession, in)
	if err != nil {
		return VerifySession{}, err
	}
	var s VerifySession
	if err := v.Get(&s); err != nil {
		return VerifySession{}, err
	}
	return s, nil
}

// nonRetryable reports whether err is an application error a retry cannot fix.
func nonRetryable(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.NonRetryable()
}

// M20, D249: a Verify session is the verifier role at the run's commit, with the
// target's address and budget, a task that names the map, the tools and the
// credentials' names (never their values), and a run of its own that a retry
// does not duplicate. The run starts, with the map's commit and budget recorded.
func TestPrepareVerifySession(t *testing.T) {
	f := newVerifyFx(t, nil)
	f.credential(t, "VERIFY_PASSWORD", "hunter2-s3cret")
	f.credential(t, "VERIFY_USER", "reader@example.com")
	vr := f.newRun(t, "staging")
	s, err := f.prepare(f.input(vr), f.a)
	if err != nil {
		t.Fatal(err)
	}

	if s.Run.VerifyRunID != vr.ID.String() || s.Run.ReleaseID != "" || s.Issue.IssueID != "" || s.SHA != testBaseSHA ||
		s.Issue.Repo != "misarescu/Goodreads-Clone" || s.Issue.BaseBranch != "main" || !strings.HasPrefix(s.Issue.IssueKey, "verify-") ||
		s.Run.Branch != "agent/"+s.Issue.IssueKey+"/verify" {
		t.Errorf("session = %+v", s)
	}
	st := s.Run.Step
	if st == nil || st.Role != "verifier" || st.StepID != "verify" || st.Contract != config.ContractVerifyReport || !st.Verify || st.BudgetUSD != 2 ||
		st.Timeout != verifySessionTimeout || st.FactoryDriver || st.AskHuman || st.OpenIssue ||
		!strings.Contains(st.SystemPrompt, "You are the verifier") || !strings.Contains(st.SystemPrompt, `"title": "Verify report"`) {
		t.Fatalf("step = %+v", st)
	}
	for _, want := range []string{"`staging` at https://stage.example.com", "verify run " + vr.ID.String(), "commit " + short(testBaseSHA),
		"`.factory/verify/README.md`", "`.factory/verify/features/books.md`", "`.factory/verify/features/accounts.md`",
		"`mcp__playwright__browser_navigate`", "`mcp__verify__record_evidence`", "`mcp__verify__open_findings`", "/tmp/frankie-evidence",
		"`$VERIFY_PASSWORD`", "`$VERIFY_USER`", "capped at $2.00"} {
		if !strings.Contains(s.Issue.Spec, want) {
			t.Errorf("task lacks %q:\n%s", want, s.Issue.Spec)
		}
	}
	for _, not := range []string{"hunter2-s3cret", "reader@example.com", "notes.txt", "elsewhere.md"} {
		if strings.Contains(s.Issue.Spec, not) {
			t.Errorf("task has %q:\n%s", not, s.Issue.Spec)
		}
	}
	if p := releasePrompt(s.Issue, st.Contract); !strings.HasSuffix(p, "the JSON result your instructions describe.") {
		t.Errorf("prompt = %q", p)
	}

	got, err := f.st.GetVerifyRun(t.Context(), vr.ID)
	if err != nil || got.Status != domain.VerifyRunning || got.MapSHA != testBaseSHA || got.BudgetUSD != 2 || got.StartedAt == nil {
		t.Errorf("verify run = %+v, %v; want it running with the map's commit and the target's budget", got, err)
	}
	runs, err := f.st.ListVerifyRunRuns(t.Context(), vr.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != domain.ExecRunning || runs[0].ID.String() != s.Run.RunID {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if again, err := f.prepare(f.input(vr), f.a); err != nil || again.Run.RunID != s.Run.RunID || again.Run.StepRunID != s.Run.StepRunID {
		t.Errorf("a retry = %+v, %v; want the same run and step", again.Run, err)
	}
}

// frk-25, D286: a run given a release's issues names each one, and how to prove
// it, in the task's changes to prove section; a run started another way has none.
func TestPrepareVerifySessionChanges_FRK25(t *testing.T) {
	f := newVerifyFx(t, nil)
	in := f.input(f.newRun(t, "staging"))
	in.Changes = []VerifyChangeInput{{IssueID: uuid.New(), Key: "gc-42", Title: "Search shows the author", Type: domain.IssueStory,
		Labels: []string{"needs-spec-approval"}, Flag: "new-ui", Spec: "Search results show the author.",
		AcceptanceCriteria: []string{"The author is under the title."}}}
	s, err := f.prepare(in, f.a)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Changes to prove", "### gc-42 - Search shows the author", "- Type: story",
		"- Labels: needs-spec-approval", "- Feature flag: `new-ui`", "Search results show the author.", "- The author is under the title.",
		"walk the map's journeys as usual"} {
		if !strings.Contains(s.Issue.Spec, want) {
			t.Errorf("task lacks %q:\n%s", want, s.Issue.Spec)
		}
	}

	plain, err := f.prepare(f.input(f.newRun(t, "staging")), f.a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.Issue.Spec, "Changes to prove") {
		t.Errorf("a run without changes has the section:\n%s", plain.Issue.Spec)
	}
}

// M20, D249: without a budget of the target's, the role's is the run's; a repo
// without a map is told so; the repo's own verifier role and image choice are
// the run's, at the commit it reads; a ref names where the map is read from.
func TestPrepareVerifySessionDefaults(t *testing.T) {
	t.Run("the role's budget", func(t *testing.T) {
		f := newVerifyFx(t, nil)
		s, err := f.prepare(f.input(f.newRun(t, "prod")), f.a)
		if err != nil || s.Run.Step.BudgetUSD != 3 || !strings.Contains(s.Issue.Spec, "No credentials are stored for this target") {
			t.Errorf("session = %+v, %v", s.Run.Step, err)
		}
	})
	t.Run("no map", func(t *testing.T) {
		f := newVerifyFx(t, nil)
		for p := range f.files {
			if strings.HasPrefix(p, ".factory/verify/") {
				delete(f.files, p)
			}
		}
		s, err := f.prepare(f.input(f.newRun(t, "staging")), f.a)
		if err != nil || !strings.Contains(s.Issue.Spec, "no feature map") || strings.Contains(s.Issue.Spec, "Read `.factory/verify/README.md`") {
			t.Errorf("task = %q, %v", s.Issue.Spec, err)
		}
	})
	t.Run("the repo's role and image", func(t *testing.T) {
		f := newVerifyFx(t, map[string]string{
			config.ProjectConfigPath: verifyConfig + "  image:\n    setup: .factory/verify/setup.sh\negress:\n  allow: [stage.example.com]\n",
			".factory/roles/verifier.yaml": "name: verifier\nversion: 5\nsystem_prompt_file: v.md\nverify: true\ndefault_harness: opencode\ndefault_budget_usd: 1.5\n" +
				"output_contract:\n  schema: verify-report\n",
			".factory/roles/v.md": "Verify like a librarian.",
		})
		s, err := f.prepare(f.input(f.newRun(t, "prod")), f.a)
		if err != nil {
			t.Fatal(err)
		}
		st := s.Run.Step
		if st.RoleVersion != 5 || !strings.HasPrefix(st.SystemPrompt, "Verify like a librarian.") || st.Harness != "opencode" || st.BudgetUSD != 1.5 {
			t.Errorf("step = %+v", st)
		}
		if s.Image.Setup != ".factory/verify/setup.sh" || s.Image.Ref != "" || len(s.Issue.EgressAllow) != 1 || s.Issue.EgressAllow[0] != "stage.example.com" {
			t.Errorf("image = %+v, egress %v", s.Image, s.Issue.EgressAllow)
		}
		// The tools carry the names the role's harness shows the model.
		for _, want := range []string{"`playwright_browser_navigate`", "`verify_record_evidence`"} {
			if !strings.Contains(s.Issue.Spec, want) {
				t.Errorf("task lacks %q:\n%s", want, s.Issue.Spec)
			}
		}
	})
	t.Run("a ref", func(t *testing.T) {
		const ref = "abcdef0123456789abcdef0123456789abcdef01"
		f := newVerifyFx(t, nil)
		in := f.input(f.newRun(t, "staging"))
		in.Ref = ref
		s, err := f.prepare(in, f.a)
		if err != nil || s.SHA != ref || s.Issue.BaseBranch != ref {
			t.Errorf("session = %+v, %v; want the map read at %s", s, err, ref)
		}
	})
}

// A run that cannot be set up is refused for good, not retried.
func TestPrepareVerifySessionRefusals_M20(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		run   func(*testing.T, *verifyFx) VerifyRunInput
	}{
		"an unknown target": {run: func(t *testing.T, f *verifyFx) VerifyRunInput {
			in := f.input(f.newRun(t, "staging"))
			in.Target = "qa"
			return in
		}},
		"an invalid config": {files: map[string]string{config.ProjectConfigPath: "verify: [oops\n"}, run: func(t *testing.T, f *verifyFx) VerifyRunInput {
			return f.input(f.newRun(t, "staging"))
		}},
		"a role that is not the verifier's": {files: map[string]string{
			".factory/roles/verifier.yaml": "name: verifier\nversion: 2\nsystem_prompt_file: v.md\n", ".factory/roles/v.md": "x"},
			run: func(t *testing.T, f *verifyFx) VerifyRunInput { return f.input(f.newRun(t, "staging")) }},
		"a run that is over": {run: func(t *testing.T, f *verifyFx) VerifyRunInput {
			r := f.newRun(t, "staging")
			if _, err := f.st.FinishVerifyRun(t.Context(), store.FinishVerifyRun{ID: r.ID, Status: domain.VerifyError, Summary: "x"}); err != nil {
				t.Fatal(err)
			}
			return f.input(r)
		}},
		"a bad id": {run: func(*testing.T, *verifyFx) VerifyRunInput {
			return VerifyRunInput{VerifyRunID: "nope", ProjectID: "nope"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVerifyFx(t, tc.files)
			_, err := f.prepare(tc.run(t, f), f.a)
			if err == nil || !nonRetryable(err) {
				t.Errorf("err = %v, want a refusal a retry cannot fix", err)
			}
		})
	}
}

// The task names the tools the way each harness shows them to the model, the
// browser's screenshots by what the model can read, and the map by what the
// repository has.
func TestVerifyTask_M20(t *testing.T) {
	d := verifyTaskData{RunID: uuid.MustParse("11111111-2222-3333-4444-555555555555"), Target: "staging", URL: "https://stage.example.com",
		Repo: "acme/web", SHA: testBaseSHA, Trigger: domain.VerifyTriggerSchedule, BudgetUSD: 1.5}
	for harness, want := range map[string]string{"": "mcp__verify__open_findings", "claude-code": "mcp__verify__open_findings", "opencode": "verify_open_findings",
		"antigravity": "mcp_verify_open_findings", "pi": "mcp__verify__open_findings", "codex": "mcp__verify__open_findings"} {
		d.Harness = harness
		if task := verifyTask(d); !strings.Contains(task, "`"+want+"`") {
			t.Errorf("harness %q: task lacks %q:\n%s", harness, want, task)
		}
	}
	d.Harness = ""
	if task := verifyTask(d); !strings.Contains(task, "A screenshot is not shown to you") || !strings.Contains(task, "no feature map") || !strings.Contains(task, "started by: schedule") {
		t.Errorf("task = %s", task)
	}
	d.BrowserImages, d.MapFiles = true, []string{".factory/verify/features/a.md"}
	if task := verifyTask(d); !strings.Contains(task, "also returned to you as an image") || !strings.Contains(task, "has no `.factory/verify/README.md`") {
		t.Errorf("task = %s", task)
	}
	d.MapFiles = nil
	for i := range maxMapFilesListed + 5 {
		d.MapFiles = append(d.MapFiles, ".factory/verify/features/f"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+".md")
	}
	if task := verifyTask(d); !strings.Contains(task, "... and 5 more") {
		t.Errorf("a long map is not cut:\n%s", task)
	}
}

// frk-26, D286: finishing a run records one proof per release issue it was
// given: the report's status, notes, steps and the run's evidence it cites; an
// issue the report never answered is inconclusive "not reached", which covers a
// run that ended in error or spent its budget. A retry records each proof once.
func TestFinishVerifyRunRecordsChanges_FRK26(t *testing.T) {
	f := newVerifyFx(t, nil)
	vr := f.newRun(t, "staging")
	if _, err := f.prepare(f.input(vr), f.a); err != nil {
		t.Fatal(err)
	}
	rel := f.release(t, "deadbeefcafe")
	i1, i2, i3 := f.issue(t, "Search shows the author"), f.issue(t, "The button does nothing"), f.issue(t, "Rewrite the schema")
	ev, err := f.st.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{VerifyRunID: vr.ID, ObjectKey: "verify/x/1.png",
		Kind: domain.EvidenceScreenshot, ContentType: "image/png", SizeBytes: 3, Caption: "the button"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := json.Marshal(domain.VerifyReport{Journeys: []domain.VerifyJourney{}, Findings: []domain.VerifyReportFinding{}, Uncovered: []domain.VerifyUncovered{},
		Changes: []domain.VerifyChange{
			{Issue: i1.Key, Status: domain.ChangeVerified, Steps: []string{"open the book"}, Evidence: []string{ev.ID.String(), uuid.New().String()}},
			{Issue: i2.Key, Status: domain.ChangeFailed, Notes: "the button does nothing", Steps: []string{"click Save"}},
		}, Summary: "proved the changes"})
	if err != nil {
		t.Fatal(err)
	}
	finish := VerifyFinish{VerifyRunID: vr.ID.String(), Status: domain.VerifyFailed, Summary: "proved the changes", Report: report,
		ReleaseID: rel.ID.String(), Changes: []VerifyChangeInput{
			{IssueID: i1.ID, Key: i1.Key, Title: i1.Title},
			{IssueID: i2.ID, Key: i2.Key, Title: i2.Title},
			{IssueID: i3.ID, Key: i3.Key, Title: i3.Title},
		}}
	for range 2 { // idempotent
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishVerifyRun, finish); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.st.ListVerifyChangesForRelease(t.Context(), rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("proofs = %+v; want one per release issue", got)
	}
	byIssue := map[uuid.UUID]store.VerifyRunChange{}
	for _, c := range got {
		byIssue[c.IssueID] = c
	}
	if c := byIssue[i1.ID]; c.Status != domain.ChangeVerified || !slices.Equal(c.Steps, []string{"open the book"}) ||
		!slices.Equal(c.EvidenceIDs, []uuid.UUID{ev.ID}) || c.ReleaseID != rel.ID {
		t.Errorf("verified proof = %+v", c)
	}
	if c := byIssue[i2.ID]; c.Status != domain.ChangeFailed || c.Notes != "the button does nothing" || !slices.Equal(c.Steps, []string{"click Save"}) {
		t.Errorf("failed proof = %+v", c)
	}
	if c := byIssue[i3.ID]; c.Status != domain.ChangeInconclusive || c.Notes != "not reached" {
		t.Errorf("unanswered proof = %+v", c)
	}

	// A run with no valid report records every release issue as not reached,
	// which covers a run that ended in error or spent its budget.
	g := newVerifyFx(t, nil)
	gvr := g.newRun(t, "staging")
	gi := g.issue(t, "Search shows the author")
	if _, err := activityEnv(g.a).ExecuteActivity(g.a.FinishVerifyRun, VerifyFinish{VerifyRunID: gvr.ID.String(), Status: domain.VerifyError,
		Summary: "boom", Changes: []VerifyChangeInput{{IssueID: gi.ID, Key: gi.Key}}}); err != nil {
		t.Fatal(err)
	}
	if rows, err := g.st.ListVerifyChangesForIssue(t.Context(), gi.ID); err != nil || len(rows) != 1 || rows[0].Status != domain.ChangeInconclusive || rows[0].Notes != "not reached" {
		t.Errorf("an errored run's proofs = %+v, %v", rows, err)
	}
}

func (f *verifyFx) ensure(a *Activities, s VerifySession) (string, error) {
	v, err := activityEnv(a).ExecuteActivity(a.EnsureVerifierImage, s)
	if err != nil {
		return "", err
	}
	var ref string
	if err := v.Get(&ref); err != nil {
		return "", err
	}
	return ref, nil
}

// M20, D249: the session's image is the platform's verifier image, an external
// image the project pins, or the verifier image with the layer the project's
// setup script makes, built once and reused.
func TestEnsureVerifierImage(t *testing.T) {
	session := VerifySession{SHA: testBaseSHA, Issue: IssueRunInput{Repo: "misarescu/Goodreads-Clone", IssueKey: "verify-abc"}}
	f := newVerifyFx(t, map[string]string{".factory/verify/setup.sh": "#!/usr/bin/env bash\nnpm i -g @redocly/cli\n", ".factory/verify/empty.sh": " \n"})

	if ref, err := f.ensure(f.a, session); err != nil || ref != verifyVerifierImage {
		t.Errorf("the default image = %q, %v", ref, err)
	}
	pinned := session
	pinned.Image.Ref = "ghcr.io/acme/verifier@sha256:" + strings.Repeat("a", 64)
	if ref, err := f.ensure(f.a, pinned); err != nil || ref != pinned.Image.Ref {
		t.Errorf("a pinned image = %q, %v", ref, err)
	}

	t.Run("a layer", func(t *testing.T) {
		reg := memRegistry{}
		b := &memBuilder{reg: reg}
		a := *f.a
		a.Toolchain = &images.Ensurer{Registry: reg, Builder: b, Digests: memDigests{}, PullHost: "localhost:30500"}
		setup := session
		setup.Image.Setup = ".factory/verify/setup.sh"
		first, err := f.ensure(&a, setup)
		if err != nil || !strings.HasPrefix(first, "localhost:30500/verifiers/misarescu/goodreads-clone@sha256:") {
			t.Fatalf("image = %q, %v", first, err)
		}
		if again, err := f.ensure(&a, setup); err != nil || again != first || len(b.builds) != 1 {
			t.Errorf("a second run = %q, %v, %d builds; want the image reused", again, err, len(b.builds))
		}
		spec, _ := b.builds[0].Spec.(images.VerifierSetup)
		if spec.Base != verifyVerifierImage || !strings.Contains(string(spec.Script), "@redocly/cli") || b.builds[0].Repository != "verifiers/misarescu/goodreads-clone" {
			t.Errorf("build = %+v", b.builds[0])
		}
	})
	t.Run("refusals", func(t *testing.T) {
		reg := memRegistry{}
		withBuilds := *f.a
		withBuilds.Toolchain = &images.Ensurer{Registry: reg, Builder: &memBuilder{reg: reg}, Digests: memDigests{}, PullHost: "localhost:30500"}
		noImage := withBuilds
		noImage.Agent.VerifierImage = ""
		missing, empty := session, session
		missing.Image.Setup, empty.Image.Setup = ".factory/verify/missing.sh", ".factory/verify/empty.sh"
		withSetup := session
		withSetup.Image.Setup = ".factory/verify/setup.sh"
		for name, c := range map[string]struct {
			a *Activities
			s VerifySession
		}{
			"no verifier image":         {&noImage, session},
			"no builds in this cluster": {f.a, withSetup},
			"a script that is missing":  {&withBuilds, missing},
			"a script that is empty":    {&withBuilds, empty},
		} {
			if _, err := f.ensure(c.a, c.s); err == nil || !nonRetryable(err) {
				t.Errorf("%s: err = %v, want a refusal a retry cannot fix", name, err)
			}
		}
	})
}

// A Verify run ends once, with its report; its agent run ends with it, failed
// when a step failed.
func TestFinishVerifyRun_M20(t *testing.T) {
	f := newVerifyFx(t, nil)
	vr := f.newRun(t, "staging")
	s, err := f.prepare(f.input(vr), f.a)
	if err != nil {
		t.Fatal(err)
	}
	step, _ := uuid.Parse(s.Run.StepRunID)
	if _, err := f.st.TransitionStepRun(t.Context(), step, domain.ExecPending, domain.ExecRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.TransitionStepRun(t.Context(), step, domain.ExecRunning, domain.ExecSucceeded); err != nil {
		t.Fatal(err)
	}
	finish := VerifyFinish{VerifyRunID: vr.ID.String(), Status: domain.VerifyFailed, Summary: "the cover overlaps the title", Report: []byte(`{"summary":"x"}`)}
	for range 2 { // idempotent
		if _, err := activityEnv(f.a).ExecuteActivity(f.a.FinishVerifyRun, finish); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.st.GetVerifyRun(t.Context(), vr.ID)
	if err != nil || got.Status != domain.VerifyFailed || got.Summary != "the cover overlaps the title" || got.FinishedAt == nil || string(got.Report) == "" {
		t.Errorf("verify run = %+v, %v", got, err)
	}
	runs, err := f.st.ListVerifyRunRuns(t.Context(), vr.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != domain.ExecSucceeded {
		t.Errorf("runs = %+v, %v; want the agent run succeeded with its step", runs, err)
	}

	// A step that did not succeed fails the agent run, and a run that never got
	// as far as its agent run still ends.
	g := newVerifyFx(t, nil)
	r := g.newRun(t, "staging")
	if _, err := g.prepare(g.input(r), g.a); err != nil {
		t.Fatal(err)
	}
	if _, err := activityEnv(g.a).ExecuteActivity(g.a.FinishVerifyRun, VerifyFinish{VerifyRunID: r.ID.String(), Status: domain.VerifyError, Summary: "boom"}); err != nil {
		t.Fatal(err)
	}
	if runs, err := g.st.ListVerifyRunRuns(t.Context(), r.ID); err != nil || len(runs) != 1 || runs[0].Status != domain.ExecFailed {
		t.Errorf("runs = %+v, %v; want the agent run failed", runs, err)
	}
	q := g.newRun(t, "prod")
	if _, err := activityEnv(g.a).ExecuteActivity(g.a.FinishVerifyRun, VerifyFinish{VerifyRunID: q.ID.String(), Status: domain.VerifyError, Summary: "no run"}); err != nil {
		t.Fatal(err)
	}
	if got, err := g.st.GetVerifyRun(t.Context(), q.ID); err != nil || got.Status != domain.VerifyError {
		t.Errorf("verify run = %+v, %v", got, err)
	}
	if _, err := activityEnv(g.a).ExecuteActivity(g.a.FinishVerifyRun, VerifyFinish{VerifyRunID: q.ID.String(), Status: domain.VerifyRunning}); err == nil {
		t.Error("a status that is not an end was accepted")
	}
}
