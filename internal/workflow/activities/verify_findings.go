package activities

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
		if err := a.fileFindings(ctx, vr, report); err != nil {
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

// fileFindings files each finding of the report that the run has not filed yet.
func (a *Activities) fileFindings(ctx context.Context, vr store.VerifyRun, report domain.VerifyReport) error {
	if len(report.Findings) == 0 {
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
	var todo []domain.VerifyReportFinding
	for _, f := range report.Findings {
		if !filed[f.Fingerprint] {
			todo = append(todo, f)
		}
	}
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
			errs = append(errs, fmt.Errorf("finding %s: %w", f.Fingerprint, err))
		}
	}
	return errors.Join(errs...)
}

// fileFinding opens the finding's issue, or comments on the open issue that has
// its fingerprint for the run's target, and records which.
func (a *Activities) fileFinding(ctx context.Context, fl filing, f domain.VerifyReportFinding) error {
	var match *domain.ExternalIssue
	for i := range fl.open {
		if fp, target, ok := verifyMarkerOf(fl.open[i].Body); ok && fp == f.Fingerprint && target == fl.vr.Target {
			match = &fl.open[i]
			break
		}
	}
	rec := store.NewVerifyFinding{VerifyRunID: fl.vr.ID, Fingerprint: f.Fingerprint, Title: f.Title}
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
		created, err := fl.tr.CreateIssue(ctx, domain.NewExternalIssue{Title: neutralize(f.Title), Body: fl.issueBody(f), Labels: fl.labels})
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
func (fl filing) issueBody(f domain.VerifyReportFinding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Severity**: %s\n**Target**: `%s`\n**Feature**: %s\n**Journey**: %s\n\n", f.Severity, fl.vr.Target, neutralize(f.Feature), neutralize(f.Journey))
	b.WriteString("### Steps to reproduce\n\n")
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
func (fl filing) comment(f domain.VerifyReportFinding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Seen again by %s of the target `%s`.\n\n**Actual**: %s\n\n", fl.runRef(), fl.vr.Target, neutralize(strings.TrimSpace(f.Actual)))
	b.WriteString("**Steps**\n\n")
	writeSteps(&b, f.Steps)
	if lines := fl.evidenceLines(f); len(lines) > 0 {
		b.WriteString("\n**Evidence**\n\n" + strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}
