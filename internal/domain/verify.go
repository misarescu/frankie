package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// VerifyRunStatus is where a Verify run stands (M20, D217, D247). A run is
// queued, then running, then ends in exactly one of the others: passed (every
// journey passed), failed (the agent found something), inconclusive (the
// budget ran out, or part of the map was not covered, and nothing failed) or
// error (Frankie failed to run it).
type VerifyRunStatus string

// The statuses of a Verify run.
const (
	VerifyQueued       VerifyRunStatus = "queued"
	VerifyRunning      VerifyRunStatus = "running"
	VerifyPassed       VerifyRunStatus = "passed"
	VerifyFailed       VerifyRunStatus = "failed"
	VerifyInconclusive VerifyRunStatus = "inconclusive"
	VerifyError        VerifyRunStatus = "error"
)

// Terminal reports whether the status is an end state.
func (s VerifyRunStatus) Terminal() bool {
	switch s {
	case VerifyPassed, VerifyFailed, VerifyInconclusive, VerifyError:
		return true
	}
	return false
}

// VerifyTrigger is why a Verify run started.
type VerifyTrigger string

// The triggers of a Verify run: the target's schedule, a release that passed
// the target's stage, a person, or the proof run that ends verify-map and
// verify-maintain (D251).
const (
	VerifyTriggerSchedule VerifyTrigger = "schedule"
	VerifyTriggerRelease  VerifyTrigger = "release"
	VerifyTriggerOnDemand VerifyTrigger = "on-demand"
	VerifyTriggerProve    VerifyTrigger = "prove"
)

// EvidenceKind says what a piece of evidence is.
type EvidenceKind string

// The kinds of evidence a Verify run keeps.
const (
	EvidenceScreenshot EvidenceKind = "screenshot"
	EvidenceResponse   EvidenceKind = "response"
	EvidenceLog        EvidenceKind = "log"
	EvidenceOther      EvidenceKind = "other"
)

// Valid reports whether k is a known kind.
func (k EvidenceKind) Valid() bool {
	switch k {
	case EvidenceScreenshot, EvidenceResponse, EvidenceLog, EvidenceOther:
		return true
	}
	return false
}

// FindingAction is what a Verify run did with a finding: opened a new
// verify-found issue, or commented on the open one with the same fingerprint.
type FindingAction string

// The actions on a finding.
const (
	FindingOpened    FindingAction = "opened"
	FindingCommented FindingAction = "commented"
)

// VerifyLabel is the label of the issues a Verify run files (D217).
const VerifyLabel = "verify-found"

// JourneyStatus is the result of one journey of a Verify run.
type JourneyStatus string

// The results of a journey.
const (
	JourneyPassed       JourneyStatus = "passed"
	JourneyFailed       JourneyStatus = "failed"
	JourneyInconclusive JourneyStatus = "inconclusive"
)

// ChangeStatus is how one release issue's proof ended (D286). It is not a run
// status: not-verifiable is an expected answer for a change with no
// user-visible behavior, and it neither fails nor inconcludes a run.
type ChangeStatus string

// The results of a change's proof.
const (
	ChangeVerified      ChangeStatus = "verified"
	ChangeFailed        ChangeStatus = "failed"
	ChangeInconclusive  ChangeStatus = "inconclusive"
	ChangeNotVerifiable ChangeStatus = "not-verifiable"
)

// Valid reports whether s is a known change status.
func (s ChangeStatus) Valid() bool {
	switch s {
	case ChangeVerified, ChangeFailed, ChangeInconclusive, ChangeNotVerifiable:
		return true
	}
	return false
}

// FindingSeverity is how much a finding matters.
type FindingSeverity string

// The severities of a finding.
const (
	SeverityLow    FindingSeverity = "low"
	SeverityMedium FindingSeverity = "medium"
	SeverityHigh   FindingSeverity = "high"
)

// VerifyReport is the verifier role's result (contract verify-report, D246),
// described to the agent by roles/schemas/verify-report.json. It reports what
// the agent found, not every step it took.
type VerifyReport struct {
	// Journeys are the user journeys the agent walked, with how each ended.
	Journeys []VerifyJourney `json:"journeys"`
	// Findings are the problems, one per fingerprint.
	Findings []VerifyReportFinding `json:"findings"`
	// Uncovered are the features or journeys the agent could not cover.
	Uncovered []VerifyUncovered `json:"uncovered"`
	// Changes are the release's issues the agent proved, one per issue, when
	// the run was given any (D286).
	Changes []VerifyChange `json:"changes,omitempty"`
	// Summary is a short account of the run.
	Summary string `json:"summary"`
}

// VerifyJourney is one journey of a report.
type VerifyJourney struct {
	Feature string        `json:"feature"`
	Journey string        `json:"journey"`
	Status  JourneyStatus `json:"status"`
	Notes   string        `json:"notes,omitempty"`
}

// VerifyReportFinding is one problem of a report.
type VerifyReportFinding struct {
	// Fingerprint identifies the problem across runs: the agent reuses the
	// fingerprint open_findings gave for a known one, so a repeat comments on
	// the open issue instead of opening a second.
	Fingerprint string          `json:"fingerprint"`
	Title       string          `json:"title"`
	Feature     string          `json:"feature"`
	Journey     string          `json:"journey"`
	Steps       []string        `json:"steps"`
	Expected    string          `json:"expected"`
	Actual      string          `json:"actual"`
	Evidence    []string        `json:"evidence,omitempty"` // evidence ids from record_evidence
	Severity    FindingSeverity `json:"severity"`
}

// VerifyUncovered is something the agent could not cover, and why.
type VerifyUncovered struct {
	Feature string `json:"feature"`
	Reason  string `json:"reason"`
}

// VerifyChange is one release issue a Verify run proved (D286): the issue key,
// how the proof ended, and the steps and evidence that show it.
type VerifyChange struct {
	Issue    string       `json:"issue"`
	Status   ChangeStatus `json:"status"`
	Notes    string       `json:"notes,omitempty"`
	Steps    []string     `json:"steps,omitempty"`
	Evidence []string     `json:"evidence,omitempty"` // evidence ids from record_evidence
}

// Limits of a verify report.
const (
	maxVerifyJourneys  = 100
	maxVerifyFindings  = 50
	maxVerifyUncovered = 100
	maxVerifyChanges   = 100
	maxVerifySteps     = 50
	maxVerifyEvidence  = 20
	maxVerifyText      = 4000
	maxVerifyTitle     = 200
)

// verifyFingerprintRE is the form of a finding's fingerprint: a short kebab
// slug the agent can repeat exactly.
var verifyFingerprintRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,79}$`)

// ValidVerifyFingerprint reports whether s can be a finding's fingerprint.
func ValidVerifyFingerprint(s string) bool { return verifyFingerprintRE.MatchString(s) }

// ParseVerifyReport decodes and validates a report strictly.
func ParseVerifyReport(raw []byte) (VerifyReport, error) {
	var r VerifyReport
	if err := decodeStrict(raw, &r); err != nil {
		return VerifyReport{}, fmt.Errorf("verify report: %w", err)
	}
	return r, r.Validate()
}

// Validate checks the report against the contract.
func (r VerifyReport) Validate() error {
	errs := []error{text("summary", r.Summary, maxVerifyText)}
	if len(r.Journeys) > maxVerifyJourneys {
		errs = append(errs, fmt.Errorf("journeys: %d entries, at most %d", len(r.Journeys), maxVerifyJourneys))
	}
	for i, j := range r.Journeys {
		at := fmt.Sprintf("journeys[%d]", i)
		errs = append(errs, text(at+".feature", j.Feature, maxVerifyTitle), text(at+".journey", j.Journey, maxVerifyTitle))
		switch j.Status {
		case JourneyPassed, JourneyFailed, JourneyInconclusive:
		default:
			errs = append(errs, fmt.Errorf("%s: status %q is not passed, failed or inconclusive", at, j.Status))
		}
		if len(j.Notes) > maxVerifyText {
			errs = append(errs, fmt.Errorf("%s.notes is longer than %d bytes", at, maxVerifyText))
		}
	}
	if len(r.Findings) > maxVerifyFindings {
		errs = append(errs, fmt.Errorf("findings: %d entries, at most %d", len(r.Findings), maxVerifyFindings))
	}
	seen := map[string]bool{}
	for i, f := range r.Findings {
		at := fmt.Sprintf("findings[%d]", i)
		if !verifyFingerprintRE.MatchString(f.Fingerprint) {
			errs = append(errs, fmt.Errorf("%s: fingerprint %q must be 3 to 80 lowercase letters, digits and dashes", at, f.Fingerprint))
		} else if seen[f.Fingerprint] {
			errs = append(errs, fmt.Errorf("%s: fingerprint %q is used by an earlier finding; one finding per fingerprint", at, f.Fingerprint))
		}
		seen[f.Fingerprint] = true
		errs = append(errs, text(at+".title", f.Title, maxVerifyTitle), text(at+".feature", f.Feature, maxVerifyTitle),
			text(at+".journey", f.Journey, maxVerifyTitle), text(at+".expected", f.Expected, maxVerifyText), text(at+".actual", f.Actual, maxVerifyText))
		switch f.Severity {
		case SeverityLow, SeverityMedium, SeverityHigh:
		default:
			errs = append(errs, fmt.Errorf("%s: severity %q is not low, medium or high", at, f.Severity))
		}
		if len(f.Steps) == 0 || len(f.Steps) > maxVerifySteps {
			errs = append(errs, fmt.Errorf("%s.steps: %d entries, from 1 to %d", at, len(f.Steps), maxVerifySteps))
		}
		for k, s := range f.Steps {
			if strings.TrimSpace(s) == "" || len(s) > maxVerifyText {
				errs = append(errs, fmt.Errorf("%s.steps[%d]: must be text of at most %d bytes", at, k, maxVerifyText))
			}
		}
		if len(f.Evidence) > maxVerifyEvidence {
			errs = append(errs, fmt.Errorf("%s.evidence: %d entries, at most %d", at, len(f.Evidence), maxVerifyEvidence))
		}
		for k, id := range f.Evidence {
			if strings.TrimSpace(id) == "" {
				errs = append(errs, fmt.Errorf("%s.evidence[%d]: is empty", at, k))
			}
		}
	}
	if len(r.Uncovered) > maxVerifyUncovered {
		errs = append(errs, fmt.Errorf("uncovered: %d entries, at most %d", len(r.Uncovered), maxVerifyUncovered))
	}
	for i, u := range r.Uncovered {
		at := fmt.Sprintf("uncovered[%d]", i)
		errs = append(errs, text(at+".feature", u.Feature, maxVerifyTitle), text(at+".reason", u.Reason, maxVerifyText))
	}
	if len(r.Changes) > maxVerifyChanges {
		errs = append(errs, fmt.Errorf("changes: %d entries, at most %d", len(r.Changes), maxVerifyChanges))
	}
	seenIssue := map[string]bool{}
	for i, c := range r.Changes {
		at := fmt.Sprintf("changes[%d]", i)
		errs = append(errs, text(at+".issue", c.Issue, maxVerifyTitle))
		if seenIssue[c.Issue] {
			errs = append(errs, fmt.Errorf("%s: issue %q is used by an earlier change; one change per issue", at, c.Issue))
		}
		seenIssue[c.Issue] = true
		if !c.Status.Valid() {
			errs = append(errs, fmt.Errorf("%s: status %q is not verified, failed, inconclusive or not-verifiable", at, c.Status))
		}
		if len(c.Notes) > maxVerifyText {
			errs = append(errs, fmt.Errorf("%s.notes is longer than %d bytes", at, maxVerifyText))
		}
		if len(c.Steps) > maxVerifySteps {
			errs = append(errs, fmt.Errorf("%s.steps: %d entries, at most %d", at, len(c.Steps), maxVerifySteps))
		}
		for k, s := range c.Steps {
			if strings.TrimSpace(s) == "" || len(s) > maxVerifyText {
				errs = append(errs, fmt.Errorf("%s.steps[%d]: must be text of at most %d bytes", at, k, maxVerifyText))
			}
		}
		if len(c.Evidence) > maxVerifyEvidence {
			errs = append(errs, fmt.Errorf("%s.evidence: %d entries, at most %d", at, len(c.Evidence), maxVerifyEvidence))
		}
		for k, id := range c.Evidence {
			if strings.TrimSpace(id) == "" {
				errs = append(errs, fmt.Errorf("%s.evidence[%d]: is empty", at, k))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("verify report: %w", err)
	}
	return nil
}

// Status is the status a run with this report ends in when the agent finished
// its session: failed if any finding, failed journey or failed change,
// inconclusive when part of the map was not covered, a journey could not be
// decided or a change was inconclusive and nothing failed, passed otherwise. A
// change answered not-verifiable is an expected result and does not change the
// status. A run that spent its whole budget is inconclusive whatever the
// report says; the workflow decides that (D249).
func (r VerifyReport) Status() VerifyRunStatus {
	failed := len(r.Findings) > 0
	inconclusive := len(r.Uncovered) > 0
	for _, j := range r.Journeys {
		switch j.Status {
		case JourneyFailed:
			failed = true
		case JourneyInconclusive:
			inconclusive = true
		}
	}
	for _, c := range r.Changes {
		switch c.Status {
		case ChangeFailed:
			failed = true
		case ChangeInconclusive:
			inconclusive = true
		}
	}
	switch {
	case failed:
		return VerifyFailed
	case inconclusive:
		return VerifyInconclusive
	}
	return VerifyPassed
}
