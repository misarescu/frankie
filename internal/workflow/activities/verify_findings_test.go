package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/tracker/trackertest"
)

// fakeIssues is a project's tracker: it holds issues, and records what filing
// does to them. failCreate and failComment make the nth call (1-based) fail.
type fakeIssues struct {
	trackertest.Base
	open    []domain.ExternalIssue
	listed  tracker.Query
	listErr error

	created     []domain.NewExternalIssue
	commented   []fakeComment
	failCreate  int
	failComment int

	createCalls, commentCalls int
}

type fakeComment struct{ Ref, Body string }

func (f *fakeIssues) List(_ context.Context, q tracker.Query) ([]domain.ExternalIssue, error) {
	f.listed = q
	return f.open, f.listErr
}

func (f *fakeIssues) CreateIssue(_ context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if f.createCalls++; f.createCalls == f.failCreate {
		return domain.ExternalIssue{}, errors.New("tracker unavailable")
	}
	f.created = append(f.created, in)
	n := len(f.created)
	return domain.ExternalIssue{Ref: fmt.Sprintf("https://github.com/o/r/issues/%d", 100+n), Number: 100 + n, Title: in.Title, Body: in.Body}, nil
}

func (f *fakeIssues) Comment(_ context.Context, ref, body string) error {
	if f.commentCalls++; f.commentCalls == f.failComment {
		return errors.New("tracker unavailable")
	}
	f.commented = append(f.commented, fakeComment{ref, body})
	return nil
}

func finding(fingerprint, title string) domain.VerifyReportFinding {
	return domain.VerifyReportFinding{Fingerprint: fingerprint, Title: title, Feature: "Books", Journey: "Open a book",
		Steps: []string{"Open /books/1", "Look at the cover"}, Expected: "The title is readable", Actual: "The cover overlaps the title",
		Severity: domain.SeverityMedium}
}

func reportJSON(t *testing.T, fs ...domain.VerifyReportFinding) string {
	t.Helper()
	r := domain.VerifyReport{Journeys: []domain.VerifyJourney{{Feature: "Books", Journey: "Open a book", Status: domain.JourneyFailed}},
		Findings: fs, Uncovered: []domain.VerifyUncovered{}, Summary: "walked the books"}
	if len(fs) == 0 {
		r.Journeys[0].Status = domain.JourneyPassed
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// reportWithChanges builds a report whose changes are the given entries, and no
// findings, for the D286 tests.
func reportWithChanges(t *testing.T, changes ...domain.VerifyChange) string {
	t.Helper()
	b, err := json.Marshal(domain.VerifyReport{Journeys: []domain.VerifyJourney{}, Findings: []domain.VerifyReportFinding{}, Uncovered: []domain.VerifyUncovered{},
		Changes: changes, Summary: "proved the changes"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// filingFx is a prepared Verify run and a tracker to file in.
type filingFx struct {
	*verifyFx
	vr store.VerifyRun
	tr *fakeIssues
}

func newFilingFx(t *testing.T, open ...domain.ExternalIssue) *filingFx {
	t.Helper()
	f := newVerifyFx(t, nil)
	vr := f.newRun(t, "staging")
	if _, err := f.st.StartVerifyRun(t.Context(), vr.ID); err != nil {
		t.Fatal(err)
	}
	tr := &fakeIssues{open: open}
	f.a.Trackers = trackertest.Resolver{Tracker: tr}
	f.a.IntakeLabel = "factory"
	f.a.PublicURL = "https://frankie.example"
	return &filingFx{verifyFx: f, vr: vr, tr: tr}
}

func (f *filingFx) file(t *testing.T, req VerifyFilingRequest) (VerifyOutcome, error) {
	t.Helper()
	req.VerifyRunID = f.vr.ID.String()
	if req.Status == "" {
		req.Status = "succeeded"
	}
	v, err := activityEnv(f.a).ExecuteActivity(f.a.FileVerifyFindings, req)
	if err != nil {
		return VerifyOutcome{}, err
	}
	var out VerifyOutcome
	if err := v.Get(&out); err != nil {
		return VerifyOutcome{}, err
	}
	return out, nil
}

func (f *filingFx) recorded(t *testing.T) map[string]domain.FindingAction {
	t.Helper()
	all, err := f.st.ListVerifyFindings(t.Context(), f.vr.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]domain.FindingAction{}
	for _, r := range all {
		got[r.Fingerprint] = r.Action
	}
	return got
}

// M20, D217, D249: a finding with no open issue opens one, labelled verify-found
// and with the intake label, whose body says how to reproduce it and ends with
// the markers a later run finds it by; the run records it as opened.
func TestFileVerifyFindingsOpensAnIssue(t *testing.T) {
	f := newFilingFx(t)
	ev, err := f.st.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{VerifyRunID: f.vr.ID, ObjectKey: "verify/x/1.png", Kind: domain.EvidenceScreenshot,
		ContentType: "image/png", SizeBytes: 3, Caption: "the overlap"})
	if err != nil {
		t.Fatal(err)
	}
	fd := finding("cover-overlaps-title", "Cover overlaps the title")
	fd.Evidence = []string{ev.ID.String(), "00000000-0000-0000-0000-000000000000"}
	out, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, fd), BudgetUSD: 3})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != domain.VerifyFailed || out.Summary != "walked the books" || len(out.Report) == 0 {
		t.Errorf("outcome = %+v", out)
	}
	if len(f.tr.created) != 1 || len(f.tr.commented) != 0 {
		t.Fatalf("created %d, commented %d", len(f.tr.created), len(f.tr.commented))
	}
	got := f.tr.created[0]
	if got.Title != "Cover overlaps the title" || !slices.Equal(got.Labels, []string{"factory", "bug", "verify-found"}) {
		t.Errorf("issue = %q %v", got.Title, got.Labels)
	}
	for _, want := range []string{
		"**Severity**: medium", "**Target**: `staging`", "1. Open /books/1", "2. Look at the cover", "### Expected", "The cover overlaps the title",
		fmt.Sprintf("[the overlap](https://frankie.example/verify-runs/%s#evidence-%s)", f.vr.ID, ev.ID),
		verifyMarker("cover-overlaps-title", "staging"), verifyRunMarker(f.vr.ID),
	} {
		if !strings.Contains(got.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, got.Body)
		}
	}
	if strings.Contains(got.Body, "00000000-0000") {
		t.Errorf("evidence the run never made is cited:\n%s", got.Body)
	}
	if f.tr.listed.Label != domain.VerifyLabel {
		t.Errorf("listed %+v", f.tr.listed)
	}
	if rec := f.recorded(t); len(rec) != 1 || rec["cover-overlaps-title"] != domain.FindingOpened {
		t.Errorf("recorded = %v", rec)
	}
}

// A repeat of a finding comments on the open issue with its fingerprint for the
// same target instead of opening a second; the same fingerprint on another
// target, and another fingerprint, are not repeats.
func TestFileVerifyFindingsCommentsOnTheOpenIssue_M20(t *testing.T) {
	f := newFilingFx(t,
		domain.ExternalIssue{Ref: "https://github.com/o/r/issues/4", Number: 4, Title: "Cover overlaps", Body: "x\n" + verifyMarker("cover-overlaps-title", "staging")},
		domain.ExternalIssue{Ref: "https://github.com/o/r/issues/5", Number: 5, Title: "Prod's", Body: verifyMarker("login-fails", "prod")},
		domain.ExternalIssue{Ref: "https://github.com/o/r/issues/6", Number: 6, Title: "A person's", Body: "no marker"},
	)
	out, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("cover-overlaps-title", "Cover overlaps the title"), finding("login-fails", "Login fails"))})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != domain.VerifyFailed {
		t.Errorf("status = %s", out.Status)
	}
	if len(f.tr.commented) != 1 || f.tr.commented[0].Ref != "https://github.com/o/r/issues/4" ||
		!strings.Contains(f.tr.commented[0].Body, "Seen again by [verify run "+f.vr.ID.String()[:8]+"](https://frankie.example/verify-runs/"+f.vr.ID.String()+")") ||
		!strings.Contains(f.tr.commented[0].Body, "The cover overlaps the title") {
		t.Errorf("comments = %+v", f.tr.commented)
	}
	if len(f.tr.created) != 1 || !strings.Contains(f.tr.created[0].Body, verifyMarker("login-fails", "staging")) {
		t.Errorf("created = %+v; want one for login-fails on staging", f.tr.created)
	}
	rec := f.recorded(t)
	if rec["cover-overlaps-title"] != domain.FindingCommented || rec["login-fails"] != domain.FindingOpened {
		t.Errorf("recorded = %v", rec)
	}
}

// A retry files only what is left: the finding recorded stays, and the one that
// failed is tried again. An issue this run opened before it could record it is
// recorded as opened, never commented on.
func TestFileVerifyFindingsRetries_M20(t *testing.T) {
	f := newFilingFx(t)
	f.tr.failCreate = 2
	req := VerifyFilingRequest{Result: reportJSON(t, finding("one-thing", "One"), finding("two-thing", "Two"), finding("three-thing", "Three"))}
	if _, err := f.file(t, req); err == nil || !strings.Contains(err.Error(), "two-thing") {
		t.Fatalf("a tracker that fails on the second finding: %v", err)
	}
	if len(f.tr.created) != 2 { // the first and the third; the second failed
		t.Fatalf("created %d, want 2", len(f.tr.created))
	}
	rec := f.recorded(t)
	if len(rec) != 2 || rec["one-thing"] != domain.FindingOpened || rec["three-thing"] != domain.FindingOpened {
		t.Fatalf("recorded = %v", rec)
	}

	f.tr.failCreate, f.tr.createCalls = 0, 0
	f.tr.open = slices.Clone(f.tr.created2open())
	if out, err := f.file(t, req); err != nil || out.Status != domain.VerifyFailed {
		t.Fatalf("retry = %+v, %v", out, err)
	}
	if len(f.tr.created) != 3 || !strings.Contains(f.tr.created[2].Body, verifyMarker("two-thing", "staging")) {
		t.Errorf("created %d; the retry should open only the second finding", len(f.tr.created))
	}
	if len(f.tr.commented) != 0 {
		t.Errorf("commented %+v; the retry must not comment on what it did not file", f.tr.commented)
	}
	if rec := f.recorded(t); len(rec) != 3 {
		t.Errorf("recorded = %v", rec)
	}

	// A run whose attempt created an issue and died before recording it finds
	// the issue by the run's marker and records it, with no comment and no copy.
	g := newFilingFx(t)
	g.tr.open = []domain.ExternalIssue{{Ref: "https://github.com/o/r/issues/9", Number: 9, Body: "body\n" + verifyMarker("lost-thing", "staging") + "\n" + verifyRunMarker(g.vr.ID)}}
	if _, err := g.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("lost-thing", "Lost"))}); err != nil {
		t.Fatal(err)
	}
	if len(g.tr.created) != 0 || len(g.tr.commented) != 0 {
		t.Errorf("created %d, commented %d; the issue the run opened is not filed again", len(g.tr.created), len(g.tr.commented))
	}
	if rec := g.recorded(t); rec["lost-thing"] != domain.FindingOpened {
		t.Errorf("recorded = %v", rec)
	}

	// A comment that fails is an error to retry too.
	h := newFilingFx(t, domain.ExternalIssue{Ref: "https://github.com/o/r/issues/4", Number: 4, Body: verifyMarker("known-thing", "staging")})
	h.tr.failComment = 1
	if _, err := h.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("known-thing", "Known"))}); err == nil || !strings.Contains(err.Error(), "comment on #4") {
		t.Errorf("a comment that fails: %v", err)
	}
	if rec := h.recorded(t); len(rec) != 0 {
		t.Errorf("recorded = %v; a comment that failed is not recorded", rec)
	}
}

// frk-26, D286: a failed change files a verify-found bug through the finding
// path. Its fingerprint comes from the issue key and the target, its body names
// the release, the issue and the evidence, and a repeat on the same target
// comments on the open bug instead of opening a second. A verified, an
// inconclusive and a not-verifiable change file nothing.
func TestFileVerifyFindingsFilesAFailedChange_FRK26(t *testing.T) {
	f := newFilingFx(t)
	rel := f.release(t, "deadbeefcafe")
	i1, i2, i3 := f.issue(t, "Search shows the author"), f.issue(t, "The button does nothing"), f.issue(t, "Rewrite the schema")
	ev, err := f.st.AddVerifyEvidence(t.Context(), store.NewVerifyEvidence{VerifyRunID: f.vr.ID, ObjectKey: "verify/x/1.png",
		Kind: domain.EvidenceScreenshot, ContentType: "image/png", SizeBytes: 3, Caption: "the button"})
	if err != nil {
		t.Fatal(err)
	}
	changes := []VerifyChangeInput{
		{IssueID: i1.ID, Key: i1.Key, Title: i1.Title, AcceptanceCriteria: []string{"The author is under the title."}},
		{IssueID: i2.ID, Key: i2.Key, Title: i2.Title},
		{IssueID: i3.ID, Key: i3.Key, Title: i3.Title},
	}
	report := reportWithChanges(t,
		domain.VerifyChange{Issue: i1.Key, Status: domain.ChangeVerified, Steps: []string{"open the book"}, Evidence: []string{ev.ID.String()}},
		domain.VerifyChange{Issue: i2.Key, Status: domain.ChangeFailed, Notes: "the button does nothing", Steps: []string{"click Save"},
			Evidence: []string{ev.ID.String(), "00000000-0000-0000-0000-000000000000"}},
		domain.VerifyChange{Issue: i3.Key, Status: domain.ChangeNotVerifiable, Notes: "no user-visible behavior"})
	out, err := f.file(t, VerifyFilingRequest{Result: report, ReleaseID: rel.ID.String(), Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != domain.VerifyFailed {
		t.Fatalf("outcome = %+v", out)
	}
	if len(f.tr.created) != 1 || len(f.tr.commented) != 0 {
		t.Fatalf("created %d, commented %d; want exactly one bug for the failed change", len(f.tr.created), len(f.tr.commented))
	}
	got := f.tr.created[0]
	fp := changeFingerprint(i2.Key, "staging")
	if got.Title != i2.Key+": The button does nothing" || !slices.Equal(got.Labels, []string{"factory", "bug", "verify-found"}) {
		t.Errorf("issue = %q %v", got.Title, got.Labels)
	}
	for _, want := range []string{
		"**Severity**: high", "**Target**: `staging`", "**Release**: release deadbee", "**Issue**: " + i2.Key,
		"1. click Save", "### Expected", "the change works as the issue describes", "### Actual", "the button does nothing",
		fmt.Sprintf("[the button](https://frankie.example/verify-runs/%s#evidence-%s)", f.vr.ID, ev.ID),
		verifyMarker(fp, "staging"), verifyRunMarker(f.vr.ID),
	} {
		if !strings.Contains(got.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, got.Body)
		}
	}
	if strings.Contains(got.Body, "00000000-0000") {
		t.Errorf("evidence the run never made is cited:\n%s", got.Body)
	}
	if rec := f.recorded(t); len(rec) != 1 || rec[fp] != domain.FindingOpened {
		t.Errorf("recorded = %v", rec)
	}

	// A second run that finds the same failure on the same target comments on
	// the open bug instead of opening another.
	open := domain.ExternalIssue{Ref: "https://github.com/o/r/issues/4", Number: 4, Title: got.Title, Body: got.Body}
	g := newFilingFx(t, open)
	gi := g.issue(t, "The button does nothing")
	report2 := reportWithChanges(t, domain.VerifyChange{Issue: i2.Key, Status: domain.ChangeFailed, Notes: "still nothing"})
	if _, err := g.file(t, VerifyFilingRequest{Result: report2, Changes: []VerifyChangeInput{{IssueID: gi.ID, Key: i2.Key, Title: gi.Title}}}); err != nil {
		t.Fatal(err)
	}
	if len(g.tr.created) != 0 || len(g.tr.commented) != 1 || g.tr.commented[0].Ref != open.Ref {
		t.Fatalf("created %d, commented %+v; want a comment on the open bug", len(g.tr.created), g.tr.commented)
	}
	if rec := g.recorded(t); rec[fp] != domain.FindingCommented {
		t.Errorf("recorded = %v", rec)
	}
}

// created2open lists what filing created as the open issues the tracker would
// list next time.
func (f *fakeIssues) created2open() []domain.ExternalIssue {
	var out []domain.ExternalIssue
	for i, c := range f.created {
		out = append(out, domain.ExternalIssue{Ref: fmt.Sprintf("https://github.com/o/r/issues/%d", 101+i), Number: 101 + i, Title: c.Title, Body: c.Body})
	}
	return out
}

// How the session ended decides how the run does (D249): a clean report with a
// finding fails, a clean report without passes, and what is not a clean report
// is an error, except when the budget ran out, which is inconclusive.
func TestFileVerifyFindingsStatuses_M20(t *testing.T) {
	passed := reportJSON(t)
	failed := reportJSON(t, finding("one-thing", "One"))
	uncovered, _ := json.Marshal(domain.VerifyReport{Journeys: []domain.VerifyJourney{}, Findings: []domain.VerifyReportFinding{},
		Uncovered: []domain.VerifyUncovered{{Feature: "Accounts", Reason: "no account to sign in with"}}, Summary: "partly"})
	for name, tc := range map[string]struct {
		req         VerifyFilingRequest
		want        domain.VerifyRunStatus
		wantSummary string
		created     int
		report      bool
	}{
		"nothing found":                {VerifyFilingRequest{Result: passed}, domain.VerifyPassed, "walked the books", 0, true},
		"a finding":                    {VerifyFilingRequest{Result: failed}, domain.VerifyFailed, "walked the books", 1, true},
		"a fenced report":              {VerifyFilingRequest{Result: "```json\n" + failed + "\n```"}, domain.VerifyFailed, "walked the books", 1, true},
		"something not covered":        {VerifyFilingRequest{Result: string(uncovered)}, domain.VerifyInconclusive, "partly", 0, true},
		"a failed session":             {VerifyFilingRequest{Status: "failed", Reason: "the model refused"}, domain.VerifyError, "the model refused", 0, false},
		"a session that was aborted":   {VerifyFilingRequest{Status: "aborted"}, domain.VerifyError, "the agent session aborted: no reason was given", 0, false},
		"a report that is not valid":   {VerifyFilingRequest{Result: `{"findings": 3}`}, domain.VerifyError, "the agent's report is not valid", 0, false},
		"words instead of a report":    {VerifyFilingRequest{Result: "I looked and all is well"}, domain.VerifyError, "the agent's report is not valid", 0, false},
		"a report and a spent budget":  {VerifyFilingRequest{Result: failed, BudgetUsed: true, BudgetUSD: 3}, domain.VerifyInconclusive, "$3.00 was used up", 1, true},
		"no report and a spent budget": {VerifyFilingRequest{Status: "failed", BudgetUsed: true, BudgetUSD: 3}, domain.VerifyInconclusive, "before the agent reported", 0, false},
		"words and a spent budget":     {VerifyFilingRequest{Result: "cut off in the middle", BudgetUsed: true, BudgetUSD: 1.5}, domain.VerifyInconclusive, "$1.50 was used up", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFilingFx(t)
			out, err := f.file(t, tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if out.Status != tc.want || !strings.Contains(out.Summary, tc.wantSummary) {
				t.Errorf("outcome = %s %q; want %s containing %q", out.Status, out.Summary, tc.want, tc.wantSummary)
			}
			if len(f.tr.created) != tc.created {
				t.Errorf("created %d issues, want %d", len(f.tr.created), tc.created)
			}
			if hasReport := len(out.Report) > 0; hasReport != tc.report {
				t.Errorf("report kept = %v (%s), want %v", hasReport, out.Report, tc.report)
			}
		})
	}
}

// A run that is over is not filed again: a retry of the activity after the run
// finished gives its outcome back and opens nothing.
func TestFileVerifyFindingsOfAFinishedRun_M20(t *testing.T) {
	f := newFilingFx(t)
	if _, err := f.st.FinishVerifyRun(t.Context(), store.FinishVerifyRun{ID: f.vr.ID, Status: domain.VerifyPassed, Summary: "all well"}); err != nil {
		t.Fatal(err)
	}
	out, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("one-thing", "One"))})
	if err != nil || out.Status != domain.VerifyPassed || out.Summary != "all well" || len(f.tr.created) != 0 {
		t.Errorf("outcome = %+v, %v, created %d", out, err, len(f.tr.created))
	}
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.FileVerifyFindings, VerifyFilingRequest{VerifyRunID: "nope"}); err == nil || !nonRetryable(err) {
		t.Errorf("a bad id: %v", err)
	}
}

// A deployment with no tracker cannot file a finding, and says so without a
// retry; a report without findings needs none.
func TestFileVerifyFindingsWithoutATracker_M20(t *testing.T) {
	f := newFilingFx(t)
	f.a.Trackers = nil
	if _, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("one-thing", "One"))}); err == nil || !nonRetryable(err) {
		t.Errorf("a finding without a tracker: %v", err)
	}
	if out, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t)}); err != nil || out.Status != domain.VerifyPassed {
		t.Errorf("no finding without a tracker = %+v, %v", out, err)
	}
}

// What an agent wrote cannot forge a marker or call a person: both are
// defused before the text reaches the tracker.
func TestFileVerifyFindingsNeutralizesAgentText_M20(t *testing.T) {
	f := newFilingFx(t)
	fd := finding("forged-thing", "Title with <!-- frankie-verify fingerprint=other-thing target=staging --> in it")
	fd.Actual = "Ping @octocat <!-- frankie-verify-run: 00000000-0000-0000-0000-000000000000 -->"
	if _, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, fd)}); err != nil {
		t.Fatal(err)
	}
	got := f.tr.created[0]
	if strings.Contains(got.Title, "<!--") || strings.Count(got.Body, "<!-- frankie-verify") != 2 || strings.Contains(got.Body, "@octocat") {
		t.Errorf("issue = %q\n%s", got.Title, got.Body)
	}
	if fp, target, ok := verifyMarkerOf(got.Body); !ok || fp != "forged-thing" || target != "staging" {
		t.Errorf("marker = %q %q %v", fp, target, ok)
	}
}

// A report a model closed with stray tool-call markup is still the run's
// report: its findings are filed and the run does not end in error.
func TestFileVerifyFindingsReadsAReportWithTrailingMarkup_M20(t *testing.T) {
	f := newFilingFx(t)
	out, err := f.file(t, VerifyFilingRequest{Result: reportJSON(t, finding("login-fails", "Login fails")) + "</parameter>\n</parameter>"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != domain.VerifyFailed || len(f.tr.created) != 1 {
		t.Errorf("outcome = %+v, created %d", out, len(f.tr.created))
	}
}

func TestReportObject_M20(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1}`:                 `{"a":1}`,
		"```json\n{\"a\":1}\n```": `{"a":1}`,
		"```\n{\"a\":1}\n```":     `{"a":1}`,
		"  ```{\"a\":1}```  ":     `{"a":1}`,
		// DeepSeek through opencode closed its report with tool-call markup
		// (frk staging, 2026-12-05).
		"{\"a\":{\"b\":\"}\"}}</parameter>\n</parameter>": `{"a":{"b":"}"}}`,
		"Here is the report:\n{\"a\":1}\nDone.":           `{"a":1}`,
		"```":                                             "```",
		"text ``` more":                                   "text ``` more",
		`{"a":`:                                           `{"a":`,
	} {
		if got := reportObject(in); got != want {
			t.Errorf("reportObject(%q) = %q, want %q", in, got, want)
		}
	}
}
