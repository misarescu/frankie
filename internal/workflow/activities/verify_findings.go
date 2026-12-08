package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// Filing a Verify run's findings (M20, D217, D249): each finding of the
// verifier's report becomes one issue labelled verify-found, or a comment on
// the open one that already has its fingerprint for this target.

// verifyMarkerRE finds the marker every issue a Verify run opens carries, which
// names the finding's fingerprint and the target it was found on.
var verifyMarkerRE = regexp.MustCompile(`<!-- frankie-verify fingerprint=([a-z0-9][a-z0-9-]{2,79}) target=([a-z][a-z0-9-]*) -->`)

// verifyMarker is the marker of a finding's issue.
func verifyMarker(fingerprint, target string) string {
	return fmt.Sprintf("<!-- frankie-verify fingerprint=%s target=%s -->", fingerprint, target)
}

// verifyRunMarker names the Verify run that opened an issue, so a retried
// activity that finds the issue it opened before does not comment on it.
func verifyRunMarker(runID uuid.UUID) string {
	return "<!-- frankie-verify-run: " + runID.String() + " -->"
}

// verifyMarkerOf reads the marker of an issue body.
func verifyMarkerOf(body string) (fingerprint, target string, ok bool) {
	m := verifyMarkerRE.FindStringSubmatch(body)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// VerifyFilingRequest is how a Verify session ended, for FileVerifyFindings.
type VerifyFilingRequest struct {
	VerifyRunID string
	// Status, Reason and Result are the session's (SessionResult): its status,
	// why it failed, and the agent's final message, which is the report.
	Status, Reason, Result string
	// BudgetUsed says the session spent its whole budget.
	BudgetUsed bool
	BudgetUSD  float64
	// ReleaseID and Changes are the release the run verifies and its issues
	// (D286), which a failed change's bug names; empty for a run another trigger
	// started.
	ReleaseID string              `json:",omitempty"`
	Changes   []VerifyChangeInput `json:",omitempty"`
}

// VerifyOutcome is how a Verify run ends, as FileVerifyFindings decided it.
type VerifyOutcome struct {
	Status  domain.VerifyRunStatus
	Summary string
	// Report is the verify-report the agent returned, when it returned a valid
	// one.
	Report json.RawMessage `json:",omitempty"`
}

// FileVerifyFindings turns a finished session into the run's outcome and files
// the report's findings. A report that is valid is filed even when the budget
// ran out, but a run that spent its budget is inconclusive whatever its report
// says (D249); a session that failed for another reason, or returned no valid
// report, ends the run in error. Each finding is recorded once per run
// (idempotent per fingerprint), so a retried activity files only what is left.
func (a *Activities) FileVerifyFindings(ctx context.Context, req VerifyFilingRequest) (VerifyOutcome, error) {
	id, err := uuid.Parse(req.VerifyRunID)
	if err != nil {
		return VerifyOutcome{}, temporal.NewNonRetryableApplicationError("bad verify run id", "input", err)
	}
	vr, err := a.Store.GetVerifyRun(ctx, id)
	if err != nil {
		return VerifyOutcome{}, err
	}
	if vr.Status.Terminal() {
		return VerifyOutcome{Status: vr.Status, Summary: vr.Summary, Report: vr.Report}, nil
	}

	var report domain.VerifyReport
	var reportErr error
	if req.Status == "succeeded" {
		report, reportErr = domain.ParseVerifyReport([]byte(reportObject(req.Result)))
	}
	budget := fmt.Sprintf("the run's model budget of $%.2f was used up", req.BudgetUSD)
	switch {
	case req.Status != "succeeded" && req.BudgetUsed:
		return VerifyOutcome{Status: domain.VerifyInconclusive, Summary: budget + " before the agent reported, so nothing is known of what it did not reach"}, nil
	case req.Status != "succeeded":
		return VerifyOutcome{Status: domain.VerifyError, Summary: "the agent session " + req.Status + ": " + cmp.Or(req.Reason, "no reason was given")}, nil
	case reportErr != nil && req.BudgetUsed:
		return VerifyOutcome{Status: domain.VerifyInconclusive, Summary: budget + " and the agent's last message was not a report: " + reportErr.Error()}, nil
	case reportErr != nil:
		return VerifyOutcome{Status: domain.VerifyError, Summary: "the agent's report is not valid: " + reportErr.Error()}, nil
	}

	// A proof run of a draft map files nothing (D251): what it did not find
	// in a draft is the map's flaw, not the application's.
	if vr.Trigger != domain.VerifyTriggerProve {
		if err := a.fileFindings(ctx, vr, report, req.ReleaseID, req.Changes); err != nil {
			return VerifyOutcome{}, err
		}
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return VerifyOutcome{}, err
	}
	out := VerifyOutcome{Status: report.Status(), Summary: strings.TrimSpace(report.Summary), Report: raw}
	if req.BudgetUsed {
		out.Status = domain.VerifyInconclusive
		out.Summary = budget + ", so the run did not finish what it set out to do. " + out.Summary
	}
	return out, nil
}

// reportObject is the JSON object a model's last message carries: the first
// complete object in it, without the code fence, prose or stray tool-call
// markup a model may put around it. Without a complete object it returns the
// message unchanged, so the parse error names what is wrong.
func reportObject(s string) string {
	s = strings.TrimSpace(s)
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return s
	}
	var obj json.RawMessage
	if err := json.NewDecoder(strings.NewReader(s[start:])).Decode(&obj); err != nil {
		return s
	}
	return string(obj)
}

// filing is what filing the findings of one Verify run works with.
type filing struct {
	tr   findingTracker
	vr   store.VerifyRun
	open []domain.ExternalIssue
	// evidence is what the run kept, by evidence id.
	evidence map[string]store.VerifyEvidence
	// runURL is the run's page in the web UI, empty without a public URL.
	runURL string
	// commitURL is the commit of the feature map the run read, if known.
	commitURL string
	labels    []string
}

// filedFinding is a finding to file: a finding of the agent's report, or one
// the control plane derives from a failed change (D286), which also names the
// release and the issue the change proves.
type filedFinding struct {
	finding domain.VerifyReportFinding
	// release and issue name what a change's bug proves; empty for a finding of
	// the report.
	release, issue string
}

// fileFindings files each finding of the report, and a bug for each failed
// change (D286), that the run has not filed yet. A finding is filed once per
// run: a retried activity files only what is left.
func (a *Activities) fileFindings(ctx context.Context, vr store.VerifyRun, report domain.VerifyReport, releaseID string, changes []VerifyChangeInput) error {
	release := ""
	if hasFailedChange(report) {
		release = a.releaseName(ctx, releaseID)
	}
	todo := pendingFindings(report, release, changes, vr.Target)
	if len(todo) == 0 {
		return nil
	}
	done, err := a.Store.ListVerifyFindings(ctx, vr.ID)
	if err != nil {
		return err
	}
	filed := map[string]bool{}
	for _, f := range done {
		filed[f.Fingerprint] = true
	}
	seen := map[string]bool{}
	todo = slices.DeleteFunc(todo, func(f filedFinding) bool {
		fp := f.finding.Fingerprint
		if filed[fp] || seen[fp] {
			return true
		}
		seen[fp] = true
		return false
	})
	if len(todo) == 0 {
		return nil
	}
	if a.Trackers == nil {
		return temporal.NewNonRetryableApplicationError("this deployment has no issue tracker to file findings in", "config", nil)
	}
	tr, err := a.Trackers.ForProject(ctx, vr.ProjectID)
	if err != nil {
		return err
	}
	open, err := tr.List(ctx, tracker.Query{Label: domain.VerifyLabel})
	if err != nil {
		return fmt.Errorf("list the open findings: %w", err)
	}
	ev, err := a.Store.ListVerifyEvidence(ctx, vr.ID)
	if err != nil {
		return err
	}
	fl := filing{tr: tr, vr: vr, open: open, evidence: map[string]store.VerifyEvidence{}, runURL: a.verifyRunURL(vr.ID), labels: []string{bugLabel, domain.VerifyLabel}}
	for _, e := range ev {
		fl.evidence[e.ID.String()] = e
	}
	if a.IntakeLabel != "" {
		// Intake syncs the issue as a draft that waits for a person (D115).
		fl.labels = append([]string{a.IntakeLabel}, fl.labels...)
	}
	if repo, err := a.Store.GetPrimaryRepoForProject(ctx, vr.ProjectID); err == nil && a.GitHub != nil && vr.MapSHA != "" {
		fl.commitURL = a.GitHub.CommitURL(repo.FullName, vr.MapSHA)
	}
	var errs []error
	for _, f := range todo {
		if err := a.fileFinding(ctx, fl, f); err != nil {
			errs = append(errs, fmt.Errorf("finding %s: %w", f.finding.Fingerprint, err))
		}
	}
	return errors.Join(errs...)
}

// hasFailedChange reports whether the report failed a change, which files a bug.
func hasFailedChange(report domain.VerifyReport) bool {
	for _, c := range report.Changes {
		if c.Status == domain.ChangeFailed {
			return true
		}
	}
	return false
}

// releaseName names the release a failed change's bug reports (D286): its
// version, else its commit, else its id. Empty without a release.
func (a *Activities) releaseName(ctx context.Context, releaseID string) string {
	if releaseID == "" {
		return ""
	}
	if id, err := uuid.Parse(releaseID); err == nil {
		if rel, err := a.Store.GetRelease(ctx, id); err == nil {
			switch {
			case rel.Version != "":
				return "release " + rel.Version
			case rel.SHA != "":
				return "release " + short(rel.SHA)
			}
		}
	}
	return "release " + short(releaseID)
}

// pendingFindings is what a run has to file: the report's findings, and a bug
// for each failed change (D286). A failed change's bug names the release, the
// issue it proves and the evidence, and its fingerprint is derived from the
// issue key and the target, so a repeat on the same target recognizes it.
func pendingFindings(report domain.VerifyReport, release string, changes []VerifyChangeInput, target string) []filedFinding {
	out := make([]filedFinding, 0, len(report.Findings)+len(report.Changes))
	for _, f := range report.Findings {
		out = append(out, filedFinding{finding: f})
	}
	if len(changes) == 0 {
		return out
	}
	byKey := make(map[string]VerifyChangeInput, len(changes))
	for _, c := range changes {
		byKey[strings.TrimSpace(c.Key)] = c
	}
	for _, c := range report.Changes {
		if c.Status != domain.ChangeFailed {
			continue
		}
		in, ok := byKey[strings.TrimSpace(c.Issue)]
		if !ok {
			continue
		}
		out = append(out, failedChangeFinding(c, in, release, target))
	}
	return out
}

// failedChangeFinding is the bug a failed change files (D286): the issue's
// title and first acceptance criterion, the change's steps and evidence, and a
// fingerprint derived from the issue key and the target.
func failedChangeFinding(c domain.VerifyChange, in VerifyChangeInput, release, target string) filedFinding {
	steps := c.Steps
	if len(steps) == 0 {
		steps = []string{"Prove " + in.Key + " on " + target}
	}
	actual := strings.TrimSpace(c.Notes)
	if actual == "" {
		actual = "the change did not work as the issue describes"
	}
	expected := "the change works as the issue describes"
	if len(in.AcceptanceCriteria) > 0 {
		if a := strings.TrimSpace(in.AcceptanceCriteria[0]); a != "" {
			expected = a
		}
	}
	title := in.Key
	if t := strings.TrimSpace(in.Title); t != "" {
		title = in.Key + ": " + t
	}
	return filedFinding{
		finding: domain.VerifyReportFinding{
			Fingerprint: changeFingerprint(in.Key, target),
			Title:       clip(title, 200),
			Feature:     cmp.Or(strings.TrimSpace(in.Title), in.Key),
			Journey:     in.Key,
			Steps:       steps,
			Expected:    expected,
			Actual:      actual,
			Evidence:    c.Evidence,
			Severity:    domain.SeverityHigh,
		},
		release: release,
		issue:   in.Key,
	}
}

// changeFingerprint is the fingerprint of a failed change's bug (D286): the
// issue key and the target, so the same failure on the same target is one
// problem across runs.
func changeFingerprint(issue, target string) string {
	fp := "change-" + fingerprintSlug(issue) + "-" + fingerprintSlug(target)
	if len(fp) > 80 {
		fp = fp[:80]
	}
	return fp
}

// fingerprintSlug is s as a fingerprint allows: lowercase letters, digits and
// dashes, with no leading or trailing dash.
func fingerprintSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// fileFinding opens the finding's issue, or comments on the open issue that has
// its fingerprint for the run's target, and records which.
func (a *Activities) fileFinding(ctx context.Context, fl filing, f filedFinding) error {
	var match *domain.ExternalIssue
	for i := range fl.open {
		if fp, target, ok := verifyMarkerOf(fl.open[i].Body); ok && fp == f.finding.Fingerprint && target == fl.vr.Target {
			match = &fl.open[i]
			break
		}
	}
	rec := store.NewVerifyFinding{VerifyRunID: fl.vr.ID, Fingerprint: f.finding.Fingerprint, Title: f.finding.Title}
	switch {
	case match != nil && strings.Contains(match.Body, verifyRunMarker(fl.vr.ID)):
		// This run opened it before an earlier attempt of the activity failed to
		// record it.
		rec.Action, rec.IssueRef = domain.FindingOpened, match.Ref
	case match != nil:
		if err := fl.tr.Comment(ctx, match.Ref, fl.comment(f)); err != nil {
			return fmt.Errorf("comment on %s: %w", cmp.Or(issueKey(*match), match.Ref), err)
		}
		rec.Action, rec.IssueRef = domain.FindingCommented, match.Ref
	default:
		created, err := fl.tr.CreateIssue(ctx, domain.NewExternalIssue{Title: neutralize(f.finding.Title), Body: fl.issueBody(f), Labels: fl.labels})
		if err != nil {
			return fmt.Errorf("open the issue: %w", err)
		}
		rec.Action, rec.IssueRef = domain.FindingOpened, created.Ref
	}
	_, err := a.Store.AddVerifyFinding(ctx, rec)
	return err
}

// findingTracker is what filing needs of a tracker.
type findingTracker interface {
	Comment(ctx context.Context, ref, body string) error
	CreateIssue(ctx context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error)
}

// verifyRunURL is the page of a Verify run in the web UI; empty without a
// public URL.
func (a *Activities) verifyRunURL(id uuid.UUID) string {
	if a.PublicURL == "" {
		return ""
	}
	return strings.TrimSuffix(a.PublicURL, "/") + "/verify-runs/" + id.String()
}

// neutralize makes text an agent wrote safe to put in an issue: it cannot
// forge a marker of Frankie's, and it does not notify a person by an @ it
// happens to contain.
func neutralize(s string) string {
	s = strings.ReplaceAll(s, "<!--", "&lt;!--")
	return mentionRE.ReplaceAllString(s, "@\u200b$1")
}

var mentionRE = regexp.MustCompile(`@([A-Za-z0-9])`)

// evidenceLines lists the evidence a finding cites that belongs to the run, as
// links to the run's page when the web UI has a public address.
func (fl filing) evidenceLines(f domain.VerifyReportFinding) []string {
	var out []string
	for _, id := range f.Evidence {
		e, ok := fl.evidence[strings.TrimSpace(id)]
		if !ok {
			continue // an id the run never made is not evidence
		}
		caption := neutralize(cmp.Or(e.Caption, string(e.Kind)))
		if fl.runURL != "" {
			out = append(out, fmt.Sprintf("- [%s](%s#evidence-%s)", caption, fl.runURL, e.ID))
		} else {
			out = append(out, fmt.Sprintf("- %s (evidence %s)", caption, e.ID))
		}
	}
	return out
}

func writeSteps(b *strings.Builder, steps []string) {
	for i, s := range steps {
		fmt.Fprintf(b, "%d. %s\n", i+1, neutralize(strings.TrimSpace(s)))
	}
}

// runRef names the Verify run, as a link when the web UI has a public address.
func (fl filing) runRef() string {
	name := "verify run " + fl.vr.ID.String()[:8]
	if fl.runURL == "" {
		return name
	}
	return "[" + name + "](" + fl.runURL + ")"
}

// issueBody is the body of the issue a finding opens, ending with the markers
// later runs find it by.
func (fl filing) issueBody(file filedFinding) string {
	f := file.finding
	var b strings.Builder
	fmt.Fprintf(&b, "**Severity**: %s\n**Target**: `%s`\n**Feature**: %s\n**Journey**: %s\n", f.Severity, fl.vr.Target, neutralize(f.Feature), neutralize(f.Journey))
	if file.release != "" {
		fmt.Fprintf(&b, "**Release**: %s\n", neutralize(file.release))
	}
	if file.issue != "" {
		fmt.Fprintf(&b, "**Issue**: %s\n", neutralize(file.issue))
	}
	b.WriteString("\n### Steps to reproduce\n\n")
	writeSteps(&b, f.Steps)
	fmt.Fprintf(&b, "\n### Expected\n\n%s\n\n### Actual\n\n%s\n\n", neutralize(strings.TrimSpace(f.Expected)), neutralize(strings.TrimSpace(f.Actual)))
	if lines := fl.evidenceLines(f); len(lines) > 0 {
		b.WriteString("### Evidence\n\n" + strings.Join(lines, "\n") + "\n\n")
	}
	b.WriteString("---\n")
	fmt.Fprintf(&b, "Found by %s of the target `%s`", fl.runRef(), fl.vr.Target)
	if fl.commitURL != "" {
		fmt.Fprintf(&b, " (feature map at %s)", fl.commitURL)
	}
	b.WriteString(". Opened by Frankie; start it from Frankie's board to run the bug-fix workflow.\n\n")
	b.WriteString(verifyMarker(f.Fingerprint, fl.vr.Target) + "\n" + verifyRunMarker(fl.vr.ID) + "\n")
	return b.String()
}

// comment is what a repeat of a finding adds to its open issue.
func (fl filing) comment(file filedFinding) string {
	f := file.finding
	var b strings.Builder
	fmt.Fprintf(&b, "Seen again by %s of the target `%s`.\n\n**Actual**: %s\n\n", fl.runRef(), fl.vr.Target, neutralize(strings.TrimSpace(f.Actual)))
	b.WriteString("**Steps**\n\n")
	writeSteps(&b, f.Steps)
	if lines := fl.evidenceLines(f); len(lines) > 0 {
		b.WriteString("\n**Evidence**\n\n" + strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}
