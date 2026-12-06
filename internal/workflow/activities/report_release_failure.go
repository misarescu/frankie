package activities

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// ReleaseFailureReport is a release whose verification or deployment failed at
// a stage.
type ReleaseFailureReport struct {
	ReleaseID    string
	Repo         string
	SHA          string
	Stage        string
	URL          string `json:",omitempty"`
	Verification Verification
	// Deployment is why the stage's deployment failed, as the driver reported
	// it, including a failed rollback (M18, D224). Set, the report is of a
	// deployment that failed before it was verified, and Verification is empty.
	Deployment string `json:",omitempty"`
	RolledBack bool
	// Analysis is the release agent's answer to the failure (D129), under the
	// release-analysis contract; the issue gets it as a section when it meets
	// the contract.
	Analysis string `json:",omitempty"`
}

// bugLabel types the issue for intake (D60): a bug runs the bug-fix workflow
// once someone starts it (D94).
const bugLabel = "bug"

// releaseBugMarker identifies the issue a release opened, so a retry finds it.
func releaseBugMarker(releaseID uuid.UUID) string {
	return "<!-- frankie-release-bug: " + releaseID.String() + " -->"
}

// releaseFailureMarker identifies how a release failed, so a later release
// that fails the same way comments on the open issue instead of opening
// another (D267).
func releaseFailureMarker(req ReleaseFailureReport) string {
	return "<!-- frankie-release-failure: " + releaseFailureFingerprint(req) + " -->"
}

// releaseFailureFingerprint is the failure's repository, stage and kind, and
// for a failed verification its failing tests whatever their order, hashed so
// that a test name cannot end the marker.
func releaseFailureFingerprint(req ReleaseFailureReport) string {
	kind, tests := "deploy", []string(nil)
	if req.Deployment == "" {
		kind = "verify"
		for _, f := range req.Verification.Failures {
			tests = append(tests, strings.TrimSpace(f.Test))
		}
		slices.Sort(tests)
	}
	parts := append([]string{req.Repo, req.Stage, kind}, slices.Compact(tests)...)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}

// ReportReleaseFailure opens a bug issue on the repo's provider for a release
// whose verification or deployment failed (FR-RL-2, FR-TA-3, D115). It names the release, its
// commit, the stage and whether it was rolled back, the failing tests, and the
// suspects: the release's issues the failing tests are tagged with, or all of
// them when no failing test names one. It carries the intake label and `bug`,
// so intake syncs it as a draft bug that waits for someone to start it. An open
// bug issue an earlier release opened for the same failure (D267) gets the
// report as a comment instead. It returns the issue's reference, recorded on
// the release. Idempotent: a release opens one issue, found again by its marker
// if recording it failed; a comment made and not recorded is made again.
func (a *Activities) ReportReleaseFailure(ctx context.Context, req ReleaseFailureReport) (string, error) {
	id, err := uuid.Parse(req.ReleaseID)
	if err != nil {
		return "", temporal.NewNonRetryableApplicationError("bad release id", "input", err)
	}
	rel, err := a.Store.GetRelease(ctx, id)
	if err != nil {
		return "", err
	}
	if rel.BugIssueRef != "" {
		return rel.BugIssueRef, nil
	}
	marker := releaseBugMarker(rel.ID)
	tr, err := a.Trackers.ForProject(ctx, rel.ProjectID)
	if err != nil {
		return "", err
	}
	open, err := tr.List(ctx, tracker.Query{Label: bugLabel})
	if err != nil {
		return "", err
	}
	for _, is := range open {
		if strings.Contains(is.Body, marker) {
			return a.recordBugIssue(ctx, rel.ID, is.Ref)
		}
	}
	failure := releaseFailureMarker(req)
	var same *domain.ExternalIssue
	for i := range open {
		if strings.Contains(open[i].Body, failure) {
			same = &open[i]
			break
		}
	}

	issues := make([]domain.Issue, 0, len(rel.IssueIDs))
	for _, issueID := range rel.IssueIDs {
		is, err := a.Store.GetIssue(ctx, issueID)
		if err != nil {
			return "", err
		}
		issues = append(issues, is)
	}
	labels := []string{bugLabel}
	if a.IntakeLabel != "" {
		labels = []string{a.IntakeLabel, bugLabel}
	}
	commitURL := "https://github.com/" + req.Repo + "/commit/" + req.SHA
	if a.GitHub != nil {
		commitURL = a.GitHub.CommitURL(req.Repo, req.SHA)
	}
	report := releaseBugBody(req, rel.ID, issues, commitURL)
	if same != nil {
		if err := tr.Comment(ctx, same.Ref, "A later release failed the same way again.\n\n"+report); err != nil {
			return "", fmt.Errorf("comment on the bug issue %s: %w", same.Ref, err)
		}
		return a.recordBugIssue(ctx, rel.ID, same.Ref)
	}
	opened := "\nOpened by Frankie when the release failed verification. Start it from Frankie's board to run the bug-fix workflow.\n"
	if req.Deployment != "" {
		opened = "\nOpened by Frankie when the release failed to deploy. Start it from Frankie's board to run the bug-fix workflow.\n"
	}
	created, err := tr.CreateIssue(ctx, domain.NewExternalIssue{
		Title: releaseBugTitle(req), Body: report + opened + "\n" + marker + "\n" + failure + "\n", Labels: labels,
	})
	if err != nil {
		return "", fmt.Errorf("open the bug issue: %w", err)
	}
	return a.recordBugIssue(ctx, rel.ID, created.Ref)
}

func (a *Activities) recordBugIssue(ctx context.Context, releaseID uuid.UUID, ref string) (string, error) {
	rel, err := a.Store.SetReleaseBugIssue(ctx, releaseID, ref)
	if err != nil {
		return "", err
	}
	return rel.BugIssueRef, nil
}

// suspects splits the issue keys the failing tests are tagged with: those in
// the release are its suspects, the others were released before. When no
// failing test names an issue of the release, every issue in it is a suspect.
func suspects(inRelease []string, failures []TestFailure) (suspect, earlier []string) {
	for _, f := range failures {
		for _, k := range f.IssueKeys {
			switch {
			case slices.Contains(inRelease, k):
				if !slices.Contains(suspect, k) {
					suspect = append(suspect, k)
				}
			case !slices.Contains(earlier, k):
				earlier = append(earlier, k)
			}
		}
	}
	if len(suspect) == 0 {
		suspect = slices.Clone(inRelease)
	}
	return suspect, earlier
}

func releaseBugTitle(req ReleaseFailureReport) string {
	if req.Deployment != "" {
		return fmt.Sprintf("Release %s failed to deploy to %s", short(req.SHA), req.Stage)
	}
	f := req.Verification.Failures
	switch len(f) {
	case 0:
		return fmt.Sprintf("Release %s failed verification on %s", short(req.SHA), req.Stage)
	case 1:
		return fmt.Sprintf("Release %s failed on %s: %s", short(req.SHA), req.Stage, f[0].Test)
	}
	return fmt.Sprintf("Release %s failed on %s: %s and %d more", short(req.SHA), req.Stage, f[0].Test, len(f)-1)
}

func releaseBugBody(req ReleaseFailureReport, releaseID uuid.UUID, issues []domain.Issue, commitURL string) string {
	var b strings.Builder
	outcome := "was not rolled back"
	if req.RolledBack {
		outcome = "was rolled back"
	}
	what := "failed verification"
	if req.Deployment != "" {
		what = "failed to deploy"
	}
	fmt.Fprintf(&b, "Release `%s` of %s %s on **%s** and %s.\n\n", short(req.SHA), req.Repo, what, req.Stage, outcome)
	if d := strings.TrimSpace(req.Deployment); d != "" {
		fmt.Fprintf(&b, "**Deployment error**\n\n```\n%s\n```\n\n", strings.ReplaceAll(d, "```", "'''"))
	}
	if s := strings.TrimSpace(req.Verification.Summary); s != "" {
		fmt.Fprintf(&b, "%s\n\n", s)
	}
	if len(req.Verification.Failures) > 0 {
		b.WriteString("**Failing tests**\n\n| Test | Issues | Failure |\n|---|---|---|\n")
		for _, f := range req.Verification.Failures {
			fmt.Fprintf(&b, "| %s | %s | %s |\n", cell(f.Test), cell(strings.Join(f.IssueKeys, ", ")), cell(f.Message))
		}
		b.WriteString("\n")
	}

	keys := make([]string, 0, len(issues))
	byKey := map[string]domain.Issue{}
	for _, is := range issues {
		keys = append(keys, is.Key)
		byKey[is.Key] = is
	}
	suspect, earlier := suspects(keys, req.Verification.Failures)
	switch {
	case len(keys) == 0:
		b.WriteString("**Suspects**: the release contains no issue Frankie merged.\n\n")
	case req.Deployment != "":
		b.WriteString("**Suspects**: the deployment failed, so every issue the release contains is a suspect:\n\n")
	case len(suspect) == len(keys) && !tagged(keys, req.Verification.Failures):
		b.WriteString("**Suspects**: no failing test is tagged with an issue of this release, so every issue it contains is a suspect:\n\n")
	default:
		b.WriteString("**Suspects**: the issues of this release the failing tests are tagged with:\n\n")
	}
	for _, k := range suspect {
		is := byKey[k]
		if is.SourceRef != "" {
			fmt.Fprintf(&b, "- %s: %s (%s)\n", k, is.Title, is.SourceRef)
		} else {
			fmt.Fprintf(&b, "- %s: %s\n", k, is.Title)
		}
	}
	if len(suspect) > 0 {
		b.WriteString("\n")
	}
	if len(earlier) > 0 {
		fmt.Fprintf(&b, "The failing tests also cover issues released earlier: %s.\n\n", strings.Join(earlier, ", "))
	}

	writeAnalysis(&b, req.Analysis)
	b.WriteString("**Release**\n\n")
	fmt.Fprintf(&b, "- Commit: %s\n", commitURL)
	fmt.Fprintf(&b, "- Frankie release: `%s`\n", releaseID)
	if req.URL != "" {
		fmt.Fprintf(&b, "- Stage: %s at %s\n", req.Stage, req.URL)
	}
	return b.String()
}

// tagged reports whether a failing test names one of keys.
func tagged(keys []string, failures []TestFailure) bool {
	for _, f := range failures {
		for _, k := range f.IssueKeys {
			if slices.Contains(keys, k) {
				return true
			}
		}
	}
	return false
}

// cell makes text safe for one Markdown table cell, at most 300 characters.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:299]) + "…"
	}
	return s
}

// writeAnalysis adds the release agent's analysis of the failure (D129), when
// it meets the release-analysis contract.
func writeAnalysis(b *strings.Builder, raw string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	a, err := domain.ParseReleaseAnalysis([]byte(strings.TrimSpace(raw)))
	if err != nil {
		return
	}
	fmt.Fprintf(b, "**Analysis by the release agent**\n\n%s\n\n", strings.TrimSpace(a.Summary))
	for _, s := range a.Suspects {
		fmt.Fprintf(b, "- %s (%s): %s\n", s.Issue, s.Likelihood, strings.TrimSpace(s.Why))
	}
	if len(a.Suspects) > 0 {
		b.WriteString("\n")
	}
}
