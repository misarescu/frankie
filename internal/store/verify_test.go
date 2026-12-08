package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func mustVerifyRun(t *testing.T, s *Store, projectID uuid.UUID, target string, trigger domain.VerifyTrigger) VerifyRun {
	t.Helper()
	r, err := s.CreateVerifyRun(t.Context(), NewVerifyRun{ProjectID: projectID, Target: target, Trigger: trigger, BudgetUSD: 3,
		TemporalWorkflowID: "verify/" + uuid.NewString(), RequestedBy: "mihai"})
	if err != nil {
		t.Fatalf("CreateVerifyRun(%s): %v", target, err)
	}
	return r
}

// M20, D247: a Verify run is queued, starts once, and ends once with a status,
// summary and report; ending or starting it again changes nothing.
func TestVerifyRunLifecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	rel := mustRelease(t, s, p.ID, "abc123")

	r, err := s.CreateVerifyRun(ctx, NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease, ReleaseID: rel.ID,
		MapSHA: "m1", BudgetUSD: 3, TemporalWorkflowID: "verify/1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != domain.VerifyQueued || r.Trigger != domain.VerifyTriggerRelease || r.ReleaseID != rel.ID || r.MapSHA != "m1" || r.BudgetUSD != 3 ||
		r.StartedAt != nil || r.FinishedAt != nil || r.Report != nil || r.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", r)
	}
	if got, err := s.GetVerifyRun(ctx, r.ID); err != nil || got.ID != r.ID || got.TemporalWorkflowID != "verify/1" {
		t.Fatalf("GetVerifyRun = %+v, %v", got, err)
	}
	if _, err := s.GetVerifyRun(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run = %v, want ErrNotFound", err)
	}

	started, err := s.StartVerifyRun(ctx, r.ID)
	if err != nil || started.Status != domain.VerifyRunning || started.StartedAt == nil {
		t.Fatalf("StartVerifyRun = %+v, %v", started, err)
	}
	if again, err := s.StartVerifyRun(ctx, r.ID); err != nil || !again.StartedAt.Equal(*started.StartedAt) {
		t.Fatalf("starting twice moved started_at: %+v, %v", again, err)
	}
	if mapped, err := s.SetVerifyRunMapSHA(ctx, r.ID, "m2"); err != nil || mapped.MapSHA != "m2" {
		t.Fatalf("SetVerifyRunMapSHA = %+v, %v", mapped, err)
	}

	report := json.RawMessage(`{"journeys":[],"findings":[],"uncovered":[],"summary":"ok"}`)
	done, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: r.ID, Status: domain.VerifyPassed, Summary: "all journeys passed", Report: report})
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != domain.VerifyPassed || done.Summary != "all journeys passed" || done.FinishedAt == nil || !sameJSON(t, done.Report, report) {
		t.Fatalf("finished = %+v", done)
	}
	// A retried activity finishing again, even with another status, changes nothing.
	again, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: r.ID, Status: domain.VerifyError, Summary: "later"})
	if err != nil || again.Status != domain.VerifyPassed || again.Summary != "all journeys passed" || !again.FinishedAt.Equal(*done.FinishedAt) {
		t.Fatalf("finishing twice = %+v, %v; want the first end kept", again, err)
	}
	if after, err := s.StartVerifyRun(ctx, r.ID); err != nil || after.Status != domain.VerifyPassed {
		t.Fatalf("starting a run that is over = %+v, %v", after, err)
	}
	if _, err := s.SetVerifyRunMapSHA(ctx, r.ID, "m3"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a run that is over took a map sha: %v", err)
	}

	// An error run has no report; a queued run ends without ever starting.
	q := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	e, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: q.ID, Status: domain.VerifyError, Summary: "image build failed"})
	if err != nil || e.Status != domain.VerifyError || e.Report != nil || e.StartedAt == nil || e.FinishedAt == nil {
		t.Fatalf("error run = %+v, %v", e, err)
	}
	if _, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: q.ID, Status: domain.VerifyRunning}); err == nil {
		t.Error("a status that is not an end was accepted")
	}
	if _, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: q.ID, Status: domain.VerifyPassed, Report: json.RawMessage("{")}); err == nil {
		t.Error("a report that is not JSON was accepted")
	}
}

func TestCreateVerifyRunRejects(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	for name, in := range map[string]NewVerifyRun{
		"no project":      {Target: "staging", Trigger: domain.VerifyTriggerOnDemand},
		"no target":       {ProjectID: p.ID, Trigger: domain.VerifyTriggerOnDemand},
		"unknown trigger": {ProjectID: p.ID, Target: "staging", Trigger: "sometimes"},
		"bad target":      {ProjectID: p.ID, Target: "Staging", Trigger: domain.VerifyTriggerOnDemand},
		"negative budget": {ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerOnDemand, BudgetUSD: -1},
	} {
		if _, err := s.CreateVerifyRun(ctx, in); err == nil {
			t.Errorf("%s: the run was created", name)
		}
	}
}

// M20, D247: runs list newest first by project and target; the latest of each
// target is one query; active ones are those not over.
func TestVerifyRunLists(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	other := mustProject(t, s)

	stg1 := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerSchedule)
	prod := mustVerifyRun(t, s, p.ID, "prod-smoke", domain.VerifyTriggerOnDemand)
	stg2 := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	mustVerifyRun(t, s, other.ID, "staging", domain.VerifyTriggerOnDemand)
	for _, r := range []VerifyRun{stg1, prod} {
		if _, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: r.ID, Status: domain.VerifyFailed, Summary: "x"}); err != nil {
			t.Fatal(err)
		}
	}

	all, err := s.ListVerifyRuns(ctx, p.ID, "", 0)
	if err != nil || len(all) != 3 || all[0].ID != stg2.ID || all[1].ID != prod.ID || all[2].ID != stg1.ID {
		t.Fatalf("ListVerifyRuns = %v, %v; want newest first", runIDs(all), err)
	}
	staging, err := s.ListVerifyRuns(ctx, p.ID, "staging", 1)
	if err != nil || len(staging) != 1 || staging[0].ID != stg2.ID {
		t.Fatalf("ListVerifyRuns(staging, 1) = %v, %v", runIDs(staging), err)
	}
	latest, err := s.LatestVerifyRuns(ctx, p.ID)
	if err != nil || len(latest) != 2 || latest[0].Target != "prod-smoke" || latest[0].ID != prod.ID || latest[1].Target != "staging" || latest[1].ID != stg2.ID {
		t.Fatalf("LatestVerifyRuns = %v, %v", runIDs(latest), err)
	}
	active, err := s.ListActiveVerifyRuns(ctx, p.ID, "")
	if err != nil || len(active) != 1 || active[0].ID != stg2.ID {
		t.Fatalf("ListActiveVerifyRuns = %v, %v", runIDs(active), err)
	}
	if none, err := s.ListActiveVerifyRuns(ctx, p.ID, "prod-smoke"); err != nil || len(none) != 0 {
		t.Fatalf("ListActiveVerifyRuns(prod-smoke) = %v, %v", runIDs(none), err)
	}
}

// D281: a release gate shows the Verify run its own release started, newest
// first, whatever its status; another release's or target's run is not it.
func TestLatestReleaseVerifyRun_D281(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	rel := mustRelease(t, s, p.ID, "abc123")
	older := mustRelease(t, s, p.ID, "def456")
	start := func(target string, releaseID uuid.UUID) VerifyRun {
		t.Helper()
		r, err := s.CreateVerifyRun(ctx, NewVerifyRun{ProjectID: p.ID, Target: target, Trigger: domain.VerifyTriggerRelease, ReleaseID: releaseID,
			BudgetUSD: 3, TemporalWorkflowID: "verify/" + uuid.NewString()})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	if _, err := s.LatestReleaseVerifyRun(ctx, p.ID, "staging", rel.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no run yet = %v, want ErrNotFound", err)
	}
	first := start("staging", rel.ID)
	if _, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: first.ID, Status: domain.VerifyFailed, Summary: "x"}); err != nil {
		t.Fatal(err)
	}
	second := start("staging", rel.ID)
	start("staging", older.ID)
	start("prod-smoke", rel.ID)
	mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerSchedule)

	got, err := s.LatestReleaseVerifyRun(ctx, p.ID, "staging", rel.ID)
	if err != nil || got.ID != second.ID || got.Status != domain.VerifyQueued {
		t.Fatalf("LatestReleaseVerifyRun = %+v, %v; want the queued %s", got, err, second.ID)
	}
}

func runIDs(rs []VerifyRun) []uuid.UUID {
	out := make([]uuid.UUID, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

// M20, D247: a Verify run's agent session is a run of its own subject: it
// belongs to the Verify run alone, its steps' cost is the run's spend, and
// the run shows in the project's runs.
func TestVerifyRunAgentRun(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	is := mustIssue(t, s, p.ID, domain.IssueReady)

	snap := json.RawMessage(`{}`)
	if _, err := s.CreateRun(ctx, NewRun{VerifyRunID: v.ID, IssueID: is.ID, WorkflowSnapshot: snap, WorkflowVersion: "verify", TemporalWorkflowID: "verify/x"}); err == nil {
		t.Error("a run of an issue and a Verify run was created")
	}
	run, err := s.CreateRun(ctx, NewRun{VerifyRunID: v.ID, WorkflowSnapshot: snap, WorkflowVersion: "verify", TemporalWorkflowID: "verify/" + v.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if run.VerifyRunID != v.ID || run.IssueID != uuid.Nil || run.ReleaseID != uuid.Nil {
		t.Fatalf("run = %+v", run)
	}
	got, err := s.GetRun(ctx, run.ID)
	if err != nil || got.VerifyRunID != v.ID {
		t.Fatalf("GetRun = %+v, %v", got, err)
	}
	runs, err := s.ListVerifyRunRuns(ctx, v.ID)
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("ListVerifyRunRuns = %+v, %v", runs, err)
	}
	if spent, err := s.VerifyRunSpend(ctx, v.ID); err != nil || spent != 0 {
		t.Fatalf("spend before = %v, %v", spent, err)
	}
	sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "verify", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddStepRunUsage(ctx, sr.ID, domain.Usage{CostUSD: 0.75}); err != nil {
		t.Fatal(err)
	}
	if spent, err := s.VerifyRunSpend(ctx, v.ID); err != nil || spent != 0.75 {
		t.Fatalf("spend = %v, %v; want 0.75", spent, err)
	}

	// The run belongs to the project through its Verify run (access, D187).
	owners, err := s.q.RunProjects(ctx, uuidSlice(run.ID))
	if err != nil || len(owners) != 1 || owners[0].ProjectID != p.ID {
		t.Fatalf("RunProjects = %+v, %v", owners, err)
	}
}

// M20, D249: a Verify run has one agent run however often the workflow asks
// for it, so a retried or restarted session activity keeps one run, and the
// runs list shows the run with its Verify run and target.
func TestVerifyRunRun(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	in := NewRun{VerifyRunID: v.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "verify", TemporalWorkflowID: "verify/" + v.ID.String()}

	first, err := s.VerifyRunRun(ctx, in)
	if err != nil || first.VerifyRunID != v.ID {
		t.Fatalf("VerifyRunRun = %+v, %v", first, err)
	}
	for range 3 {
		again, err := s.VerifyRunRun(ctx, in)
		if err != nil || again.ID != first.ID {
			t.Fatalf("VerifyRunRun again = %+v, %v; want run %s", again, err, first.ID)
		}
	}
	if runs, err := s.ListVerifyRunRuns(ctx, v.ID); err != nil || len(runs) != 1 {
		t.Fatalf("runs = %d, %v; want one", len(runs), err)
	}
	if _, err := s.VerifyRunRun(ctx, NewRun{WorkflowSnapshot: in.WorkflowSnapshot, WorkflowVersion: "verify", TemporalWorkflowID: "x"}); err == nil {
		t.Error("a run without a Verify run was created")
	}
	if _, err := s.VerifyRunRun(ctx, NewRun{VerifyRunID: uuid.New(), WorkflowSnapshot: in.WorkflowSnapshot, WorkflowVersion: "verify", TemporalWorkflowID: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown Verify run = %v, want ErrNotFound", err)
	}

	listed, err := s.ListRecentRuns(ctx, 10)
	if err != nil || len(listed) != 1 || listed[0].VerifyRunID == nil || *listed[0].VerifyRunID != v.ID || listed[0].VerifyTarget != "staging" {
		t.Fatalf("ListRecentRuns = %+v, %v; want the run with its Verify run and target", listed, err)
	}
	got, err := s.GetRunSummary(ctx, first.ID)
	if err != nil || got.VerifyRunID == nil || got.VerifyTarget != "staging" {
		t.Fatalf("GetRunSummary = %+v, %v", got, err)
	}
	in2, err := s.ListRecentRunsIn(ctx, []uuid.UUID{p.ID}, 10)
	if err != nil || len(in2) != 1 || in2[0].VerifyTarget != "staging" {
		t.Fatalf("ListRecentRunsIn = %+v, %v", in2, err)
	}
}

// M20, D249: a run's id may be chosen by the caller, so its workflow ID can name it.
func TestCreateVerifyRunWithID(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	id := uuid.New()
	r, err := s.CreateVerifyRun(t.Context(), NewVerifyRun{ID: id, ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerOnDemand,
		BudgetUSD: 3, TemporalWorkflowID: "verify/" + id.String()})
	if err != nil || r.ID != id {
		t.Fatalf("CreateVerifyRun = %+v, %v; want id %s", r, err, id)
	}
}

// The budget a run resolved is recorded while the run is not over, and only then.
func TestSetVerifyRunBudget_M20(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	got, err := s.SetVerifyRunBudget(ctx, v.ID, 7.5)
	if err != nil || got.BudgetUSD != 7.5 {
		t.Fatalf("SetVerifyRunBudget = %+v, %v", got, err)
	}
	if _, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: v.ID, Status: domain.VerifyError, Summary: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetVerifyRunBudget(ctx, v.ID, 9); !errors.Is(err, ErrNotFound) {
		t.Errorf("a run that is over took a budget: %v", err)
	}
}

func uuidSlice(ids ...uuid.UUID) []uuid.UUID { return ids }

// sameJSON reports whether two JSON documents are equal whatever the key order
// or whitespace jsonb gives them.
func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// M20, D247: evidence is recorded in order with its kind; an unknown kind is
// refused.
func TestVerifyEvidence(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)

	id := uuid.New()
	shot, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{ID: id, VerifyRunID: v.ID, ObjectKey: "verify/" + v.ID.String() + "/" + id.String() + ".png",
		Kind: domain.EvidenceScreenshot, ContentType: "image/png", SizeBytes: 2048, Caption: "the book page"})
	if err != nil {
		t.Fatal(err)
	}
	if shot.ID != id || shot.Kind != domain.EvidenceScreenshot || shot.SizeBytes != 2048 || shot.Caption != "the book page" {
		t.Fatalf("evidence = %+v", shot)
	}
	resp, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{VerifyRunID: v.ID, ObjectKey: "verify/x/y.json", Kind: domain.EvidenceResponse})
	if err != nil || resp.ID == uuid.Nil || resp.ID == id {
		t.Fatalf("evidence without an id = %+v, %v", resp, err)
	}
	list, err := s.ListVerifyEvidence(ctx, v.ID)
	if err != nil || len(list) != 2 || list[0].ID != shot.ID || list[1].ID != resp.ID {
		t.Fatalf("ListVerifyEvidence = %+v, %v", list, err)
	}
	if got, err := s.GetVerifyEvidence(ctx, shot.ID); err != nil || got.ObjectKey != shot.ObjectKey {
		t.Fatalf("GetVerifyEvidence = %+v, %v", got, err)
	}
	// frk-27, D286: proofs cite evidence by id, so look them up by id too.
	if got, err := s.ListVerifyEvidenceByIDs(ctx, []uuid.UUID{shot.ID, resp.ID}); err != nil || len(got) != 2 || got[0].ID != shot.ID || got[1].ID != resp.ID {
		t.Fatalf("ListVerifyEvidenceByIDs = %+v, %v", got, err)
	}
	if got, err := s.ListVerifyEvidenceByIDs(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("ListVerifyEvidenceByIDs(nil) = %+v, %v", got, err)
	}
	if _, err := s.GetVerifyEvidence(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown evidence = %v", err)
	}
	if _, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{VerifyRunID: v.ID, ObjectKey: "k", Kind: "video"}); err == nil {
		t.Error("an unknown kind was accepted")
	}
	if _, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{VerifyRunID: v.ID, Kind: domain.EvidenceLog}); err == nil {
		t.Error("evidence without an object key was accepted")
	}
	if _, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{VerifyRunID: uuid.New(), ObjectKey: "k", Kind: domain.EvidenceLog}); err == nil {
		t.Error("evidence of an unknown run was accepted")
	}
}

// M20, D247: filing a finding is idempotent per run and fingerprint.
func TestVerifyFindings(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	is := mustIssue(t, s, p.ID, domain.IssueDraft)

	opened, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: v.ID, Fingerprint: "cover-overlaps-title", Title: "Cover overlaps the title",
		Action: domain.FindingOpened, IssueRef: "https://github.com/acme/app/issues/7"})
	if err != nil {
		t.Fatal(err)
	}
	if opened.Action != domain.FindingOpened || opened.IssueID != uuid.Nil || opened.IssueRef == "" {
		t.Fatalf("opened = %+v", opened)
	}
	// The retried activity gets the first row back, not a second.
	again, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: v.ID, Fingerprint: "cover-overlaps-title", Title: "x",
		Action: domain.FindingCommented, IssueID: is.ID})
	if err != nil || again.ID != opened.ID || again.Action != domain.FindingOpened {
		t.Fatalf("filing twice = %+v, %v; want the first row", again, err)
	}
	commented, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: v.ID, Fingerprint: "search-empty", Action: domain.FindingCommented, IssueID: is.ID, IssueRef: "#3"})
	if err != nil || commented.IssueID != is.ID {
		t.Fatalf("commented = %+v, %v", commented, err)
	}
	list, err := s.ListVerifyFindings(ctx, v.ID)
	if err != nil || len(list) != 2 || list[0].ID != opened.ID || list[1].ID != commented.ID {
		t.Fatalf("ListVerifyFindings = %+v, %v", list, err)
	}
	if _, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: v.ID, Fingerprint: "x", Action: "ignored"}); err == nil {
		t.Error("an unknown action was accepted")
	}
	if _, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: v.ID, Action: domain.FindingOpened}); err == nil {
		t.Error("a finding without a fingerprint was accepted")
	}
}

// M20, D247: credentials are per project and target, unique by name, sealed,
// rotated by replacing the secret and deleted.
func TestVerifyCredentialCRUD(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	other := mustProject(t, s)

	user, err := s.CreateVerifyCredential(ctx, NewVerifyCredential{ProjectID: p.ID, Target: "staging", Name: "GOODREADS_USER",
		SealedSecret: []byte("sealed-1"), SecretHint: "••••ana", By: "mihai"})
	if err != nil {
		t.Fatal(err)
	}
	if user.CreatedBy != "mihai" || user.UpdatedBy != "mihai" || !bytes.Equal(user.SealedSecret, []byte("sealed-1")) || user.Target != "staging" {
		t.Fatalf("created = %+v", user)
	}
	pass, err := s.CreateVerifyCredential(ctx, NewVerifyCredential{ProjectID: p.ID, Target: "staging", Name: "GOODREADS_PASSWORD", SealedSecret: []byte("sealed-2"), SecretHint: "••••wxyz"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateVerifyCredential(ctx, NewVerifyCredential{ProjectID: p.ID, Target: "prod-smoke", Name: "GOODREADS_USER", SealedSecret: []byte("s")}); err != nil {
		t.Fatalf("the same name on another target: %v", err)
	}
	if _, err := s.CreateVerifyCredential(ctx, NewVerifyCredential{ProjectID: other.ID, Target: "staging", Name: "GOODREADS_USER", SealedSecret: []byte("s")}); err != nil {
		t.Fatalf("the same name in another project: %v", err)
	}
	if _, err := s.CreateVerifyCredential(ctx, NewVerifyCredential{ProjectID: p.ID, Target: "staging", Name: "GOODREADS_USER", SealedSecret: []byte("s")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name = %v, want ErrConflict", err)
	}
	for name, in := range map[string]NewVerifyCredential{
		"lowercase name": {ProjectID: p.ID, Target: "staging", Name: "user", SealedSecret: []byte("s")},
		"name with dash": {ProjectID: p.ID, Target: "staging", Name: "A-B", SealedSecret: []byte("s")},
		"bad target":     {ProjectID: p.ID, Target: "Staging", Name: "A", SealedSecret: []byte("s")},
	} {
		if _, err := s.CreateVerifyCredential(ctx, in); err == nil {
			t.Errorf("%s was stored", name)
		}
	}

	all, err := s.ListVerifyCredentials(ctx, p.ID, "")
	if err != nil || len(all) != 3 || all[0].Target != "prod-smoke" || all[1].Name != "GOODREADS_PASSWORD" || all[2].Name != "GOODREADS_USER" {
		t.Fatalf("list = %+v, %v; want by target then name", all, err)
	}
	if st, err := s.ListVerifyCredentials(ctx, p.ID, "staging"); err != nil || len(st) != 2 {
		t.Fatalf("list(staging) = %+v, %v", st, err)
	}
	if got, err := s.GetVerifyCredential(ctx, pass.ID); err != nil || got.Name != "GOODREADS_PASSWORD" {
		t.Fatalf("get = %+v, %v", got, err)
	}

	rot, err := s.RotateVerifyCredential(ctx, pass.ID, []byte("sealed-3"), "••••1234", "ana")
	if err != nil || !bytes.Equal(rot.SealedSecret, []byte("sealed-3")) || rot.SecretHint != "••••1234" || rot.UpdatedBy != "ana" || rot.CreatedBy != "" || rot.Name != "GOODREADS_PASSWORD" {
		t.Fatalf("rotated = %+v, %v", rot, err)
	}
	if _, err := s.RotateVerifyCredential(ctx, pass.ID, nil, "", "ana"); err == nil {
		t.Error("an empty secret was accepted")
	}
	if _, err := s.RotateVerifyCredential(ctx, uuid.New(), []byte("x"), "", "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("rotating an unknown credential = %v", err)
	}

	if err := s.DeleteVerifyCredential(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteVerifyCredential(ctx, user.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice = %v, want ErrNotFound", err)
	}
	if _, err := s.GetVerifyCredential(ctx, user.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("get after delete = %v", err)
	}
}

// M20, D250: a schedule remembers when it last fired; a target's marks and the
// project's maintenance mark are separate.
func TestVerifySchedules(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)

	if at, err := s.VerifyScheduleFired(ctx, p.ID, "staging", VerifyScheduleRun); err != nil || !at.IsZero() {
		t.Fatalf("before any firing = %v, %v; want the zero time", at, err)
	}
	t1 := time.Date(2026, 12, 6, 3, 0, 0, 0, time.UTC)
	t2 := t1.Add(24 * time.Hour)
	if err := s.SetVerifyScheduleFired(ctx, p.ID, "staging", VerifyScheduleRun, t1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetVerifyScheduleFired(ctx, p.ID, "", VerifyScheduleMaintain, t2); err != nil {
		t.Fatal(err)
	}
	if at, _ := s.VerifyScheduleFired(ctx, p.ID, "staging", VerifyScheduleRun); !at.Equal(t1) {
		t.Errorf("run mark = %v, want %v", at, t1)
	}
	if at, _ := s.VerifyScheduleFired(ctx, p.ID, "", VerifyScheduleMaintain); !at.Equal(t2) {
		t.Errorf("maintain mark = %v, want %v", at, t2)
	}
	if err := s.SetVerifyScheduleFired(ctx, p.ID, "staging", VerifyScheduleRun, t2); err != nil {
		t.Fatal(err)
	}
	if at, _ := s.VerifyScheduleFired(ctx, p.ID, "staging", VerifyScheduleRun); !at.Equal(t2) {
		t.Errorf("run mark after a second firing = %v, want %v", at, t2)
	}
	if at, _ := s.VerifyScheduleFired(ctx, p.ID, "prod-smoke", VerifyScheduleRun); !at.IsZero() {
		t.Errorf("another target's mark = %v", at)
	}
	if err := s.SetVerifyScheduleFired(ctx, p.ID, "staging", "weekly", t1); err == nil {
		t.Error("an unknown kind was accepted")
	}
}

// M20, D247: deleting a project removes its Verify runs, their evidence and
// findings, credentials and schedule marks, and an unfinished Verify run keeps
// the project from being deleted.
func TestDeleteProjectPurgesVerify(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	other := mustProject(t, s)
	keep := mustVerifyRun(t, s, other.ID, "staging", domain.VerifyTriggerOnDemand)

	rel := mustRelease(t, s, p.ID, "abc123")
	mustTransitionRelease(t, s, rel.ID, domain.ReleasePending, domain.ReleaseInProgress, domain.ReleaseSucceeded)
	v, err := s.CreateVerifyRun(ctx, NewVerifyRun{ProjectID: p.ID, Target: "staging", Trigger: domain.VerifyTriggerRelease, ReleaseID: rel.ID, TemporalWorkflowID: "verify/p"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.CreateRun(ctx, NewRun{VerifyRunID: v.ID, WorkflowSnapshot: json.RawMessage(`{}`), WorkflowVersion: "verify", TemporalWorkflowID: "verify/" + v.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "verify", Attempt: 1, Kind: domain.StepAgent}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddVerifyEvidence(ctx, NewVerifyEvidence{VerifyRunID: v.ID, ObjectKey: "k", Kind: domain.EvidenceLog}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddVerifyFinding(ctx, NewVerifyFinding{VerifyRunID: v.ID, Fingerprint: "abc", Action: domain.FindingOpened}); err != nil {
		t.Fatal(err)
	}
	change, err := s.RecordVerifyChanges(ctx, []NewVerifyRunChange{{VerifyRunID: v.ID, ReleaseID: rel.ID,
		IssueID: mustIssue(t, s, p.ID, domain.IssueMerged).ID, Status: domain.ChangeVerified}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateVerifyCredential(ctx, NewVerifyCredential{ProjectID: p.ID, Target: "staging", Name: "A", SealedSecret: []byte("s")}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetVerifyScheduleFired(ctx, p.ID, "staging", VerifyScheduleRun, time.Now()); err != nil {
		t.Fatal(err)
	}

	err = s.DeleteProject(ctx, p.ID)
	var busy *ProjectBusyError
	if !errors.Is(err, ErrProjectBusy) || !errors.As(err, &busy) || busy.Blockers.ActiveRuns == 0 {
		t.Fatalf("delete while a Verify run is queued: %v, want ErrProjectBusy with active runs", err)
	}
	if _, err := s.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecCanceled); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishVerifyRun(ctx, FinishVerifyRun{ID: v.ID, Status: domain.VerifyError, Summary: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, p.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for table, col := range map[string]string{"verify_runs": "project_id", "verify_credentials": "project_id", "verify_schedules": "project_id"} {
		if n := countWhere(t, s, "SELECT count(*) FROM "+table+" WHERE "+col+" = $1", p.ID); n != 0 {
			t.Errorf("%s still has %d rows of the project", table, n)
		}
	}
	for _, table := range []string{"verify_evidence", "verify_findings", "verify_run_changes"} {
		if n := countWhere(t, s, "SELECT count(*) FROM "+table+" WHERE verify_run_id = $1", v.ID); n != 0 {
			t.Errorf("%s still has %d rows of the project's run", table, n)
		}
	}
	if n := countWhere(t, s, "SELECT count(*) FROM verify_run_changes WHERE id = $1", change[0].ID); n != 0 {
		t.Errorf("a proof of the project's run stayed")
	}
	if n := countWhere(t, s, "SELECT count(*) FROM runs WHERE id = $1", run.ID); n != 0 {
		t.Errorf("the Verify run's agent run stayed")
	}
	if _, err := s.GetVerifyRun(ctx, keep.ID); err != nil {
		t.Errorf("another project's Verify run: %v", err)
	}
}

// frk-24, D286: a Verify run records one proof per release issue, idempotently;
// a release and an issue list their proofs, and a project's verified, unmapped
// proofs are the ones a feature-map update takes.
func TestVerifyRunChanges(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	other := mustProject(t, s)
	rel := mustRelease(t, s, p.ID, "abc123")
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerRelease)
	i1 := mustIssue(t, s, p.ID, domain.IssueMerged)
	i2 := mustIssue(t, s, p.ID, domain.IssueMerged)
	i3 := mustIssue(t, s, p.ID, domain.IssueMerged)
	ev := uuid.New()

	got, err := s.RecordVerifyChanges(ctx, []NewVerifyRunChange{
		{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: i1.ID, Status: domain.ChangeVerified,
			Steps: []string{"open the release", "reload the page"}, EvidenceIDs: []uuid.UUID{ev}},
		{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: i2.ID, Status: domain.ChangeFailed, Notes: "the button does nothing"},
		{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: i3.ID, Status: domain.ChangeNotVerifiable, Notes: "no user-visible behavior"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Status != domain.ChangeVerified || !reflect.DeepEqual(got[0].Steps, []string{"open the release", "reload the page"}) ||
		!reflect.DeepEqual(got[0].EvidenceIDs, []uuid.UUID{ev}) || got[0].ReleaseID != rel.ID || got[0].IssueID != i1.ID ||
		got[0].MappedInIssue != "" || got[0].CreatedAt.IsZero() {
		t.Fatalf("RecordVerifyChanges = %+v", got)
	}

	// Recording the same proof again returns the row the first call made.
	again, err := s.RecordVerifyChanges(ctx, []NewVerifyRunChange{{VerifyRunID: v.ID, ReleaseID: rel.ID, IssueID: i1.ID,
		Status: domain.ChangeInconclusive, Notes: "rewrite", Steps: []string{"other"}}})
	if err != nil {
		t.Fatal(err)
	}
	if again[0].ID != got[0].ID || again[0].Status != domain.ChangeVerified || again[0].Notes != "" ||
		!reflect.DeepEqual(again[0].Steps, []string{"open the release", "reload the page"}) {
		t.Errorf("recording again changed the row: %+v", again[0])
	}
	if rows, err := s.ListVerifyChangesForRelease(ctx, rel.ID); err != nil || len(rows) != 3 {
		t.Fatalf("ListVerifyChangesForRelease = %d rows, %v", len(rows), err)
	}
	if rows, err := s.ListVerifyChangesForRun(ctx, v.ID); err != nil || len(rows) != 3 || rows[0].IssueID != i1.ID {
		t.Fatalf("ListVerifyChangesForRun = %+v, %v", rows, err)
	}
	if rows, err := s.ListVerifyChangesForIssue(ctx, i1.ID); err != nil || len(rows) != 1 || rows[0].IssueID != i1.ID {
		t.Fatalf("ListVerifyChangesForIssue = %+v, %v", rows, err)
	}

	// Only verified, unmapped proofs are for the feature map.
	unmapped, err := s.ListUnmappedVerifiedChanges(ctx, p.ID)
	if err != nil || len(unmapped) != 1 || unmapped[0].IssueID != i1.ID {
		t.Fatalf("ListUnmappedVerifiedChanges = %+v, %v", unmapped, err)
	}
	if rows, err := s.ListUnmappedVerifiedChanges(ctx, other.ID); err != nil || len(rows) != 0 {
		t.Fatalf("another project's unmapped changes = %+v, %v", rows, err)
	}
	if n, err := s.MarkVerifyChangesMapped(ctx, []uuid.UUID{unmapped[0].ID}, "frk-900"); err != nil || n != 1 {
		t.Fatalf("MarkVerifyChangesMapped = %d, %v", n, err)
	}
	if rows, err := s.ListUnmappedVerifiedChanges(ctx, p.ID); err != nil || len(rows) != 0 {
		t.Fatalf("after mapping, unmapped = %+v, %v", rows, err)
	}
	if rows, err := s.ListVerifyChangesForIssue(ctx, i1.ID); err != nil || rows[0].MappedInIssue != "frk-900" {
		t.Fatalf("mapped proof = %+v, %v", rows, err)
	}
}

func TestRecordVerifyChangesRejects(t *testing.T) { // frk-24, D286
	s := newTestStore(t)
	ctx := t.Context()
	p := mustProject(t, s)
	i := mustIssue(t, s, p.ID, domain.IssueMerged)
	v := mustVerifyRun(t, s, p.ID, "staging", domain.VerifyTriggerOnDemand)
	if _, err := s.RecordVerifyChanges(ctx, []NewVerifyRunChange{{VerifyRunID: v.ID, IssueID: i.ID, Status: "maybe"}}); err == nil {
		t.Error("unknown status was accepted")
	}
	if _, err := s.RecordVerifyChanges(ctx, []NewVerifyRunChange{{VerifyRunID: v.ID, Status: domain.ChangeVerified}}); err == nil {
		t.Error("a change with no issue was accepted")
	}
}
