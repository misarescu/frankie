package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// GateType is how a gate is evaluated (docs/spec/03-workflows-and-gates.md).
type GateType string

// Gate types.
const (
	GateCommand      GateType = "command"
	GateAgentVerdict GateType = "agent-verdict"
	GateHuman        GateType = "human"
	// GateProviderChecks is the repo's own CI on the provider, which the merge
	// queue waits for (D90). Definitions do not declare it.
	GateProviderChecks GateType = "provider-checks"
	// GatePreserve keeps what an earlier step changed (D95): the lines that
	// step added must still be there, e.g. a reproducing test (D97).
	GatePreserve GateType = "preserve"
	// GatePreview checks the run's change request in a preview of its head
	// (D126): the head's provider checks, the project's preview stage running
	// it, and the stage's verification against it.
	GatePreview GateType = "preview"
	// GateTestsUnchanged fails a change that modifies or deletes a test file
	// the base already had (M21, D271): a refactoring keeps behavior, so its
	// tests stay as they are. Test files it adds are fine.
	GateTestsUnchanged GateType = "tests-unchanged"
	// GateBenchmark keeps a change only when a benchmark suite shows a gain
	// past noise, before (base) and after (head) it (M21, D272).
	GateBenchmark GateType = "benchmark"
)

// Valid reports whether t is a known gate type.
func (t GateType) Valid() bool {
	return t == GateCommand || t == GateAgentVerdict || t == GateHuman || t == GateProviderChecks || t == GatePreserve || t == GatePreview || t == GateTestsUnchanged || t == GateBenchmark
}

// PreserveDetails is the Details of a preserve gate result (D95): the files
// an earlier step changed, and those that changed again since in a way that
// lost what it wrote (D97).
type PreserveDetails struct {
	Step    string         `json:"step"`
	Files   []string       `json:"files"`
	Changed []ChangedAgain `json:"changed,omitempty"`
	Error   string         `json:"error,omitempty"` // why the gate could not tell
}

// ChangedAgain is a kept file a later change touched and lost what the step
// wrote in: removed or renamed it, or modified the lines the step added (or,
// for a file the provider shows no diff for, modified it at all).
type ChangedAgain struct {
	File   string `json:"file"`
	Status string `json:"status"` // modified, removed or renamed
	// Lines are the first lines of the step's additions no longer found as
	// it wrote them; empty when the whole file counts.
	Lines []string `json:"lines,omitempty"`
}

// Passed reports whether everything the step wrote is still there.
func (d PreserveDetails) Passed() bool { return d.Error == "" && len(d.Changed) == 0 }

// TestsUnchangedDetails is the Details of a tests-unchanged gate result (D271):
// the existing test files the change modified, deleted or renamed.
type TestsUnchangedDetails struct {
	Changed []ChangedTest `json:"changed,omitempty"`
	Error   string        `json:"error,omitempty"` // why the gate could not tell
}

// ChangedTest is an existing test file a change touched.
type ChangedTest struct {
	File   string `json:"file"`
	Status string `json:"status"` // modified, removed or renamed
}

// Passed reports whether the change left every existing test file as it was.
func (d TestsUnchangedDetails) Passed() bool { return d.Error == "" && len(d.Changed) == 0 }

// PreviewDetails is the Details of a preview gate result (D126): the change
// request's head deployed to the project's preview stage and verified there.
type PreviewDetails struct {
	Stage         string `json:"stage"`
	ChangeRequest int    `json:"changeRequest"`
	SHA           string `json:"sha"`
	URL           string `json:"url,omitempty"`
	// Ran: the preview came to run the head. Passed: it passed the stage's
	// verification there.
	Ran    bool `json:"ran"`
	Passed bool `json:"passed"`
	// Summary is the verification's, or why the check stopped before it.
	Summary  string        `json:"summary,omitempty"`
	Failures []TestFailure `json:"failures,omitempty"`
	// Inconclusive: the check could not judge the head (no room for a
	// preview, the preview never ran it, the suite could not run).
	Inconclusive bool `json:"inconclusive,omitempty"`
	// Removed: the preview was taken down after the check; RemoveError says
	// why not.
	Removed     bool   `json:"removed"`
	RemoveError string `json:"removeError,omitempty"`
}

// TestFailure is one failed end-to-end test, with the issues it is tagged
// with (FR-TA-3).
type TestFailure struct {
	Test      string   `json:"test"`
	IssueKeys []string `json:"issueKeys,omitempty"`
	Message   string   `json:"message,omitempty"`
}

// ProviderChecksDetails is the Details of a provider-checks result: the
// repo's CI on the commit the merge queue is about to merge (D90).
type ProviderChecksDetails struct {
	SHA    string     `json:"sha"`
	State  CheckState `json:"state"`
	Checks []Check    `json:"checks,omitempty"`
	Error  string     `json:"error,omitempty"` // why the checks gave no verdict, e.g. a timeout
}

// Passed reports whether nothing failed: every check passed, or the repo has
// none.
func (d ProviderChecksDetails) Passed() bool {
	return d.Error == "" && (d.State == CheckSuccess || d.State == CheckNone)
}

// GatePolicy says whether a failed gate stops the run.
type GatePolicy string

// Gate policies.
const (
	GateBlocking GatePolicy = "blocking"
	GateAdvisory GatePolicy = "advisory"
)

// Valid reports whether p is a known gate policy.
func (p GatePolicy) Valid() bool { return p == GateBlocking || p == GateAdvisory }

// GateVerdict is a gate's outcome.
type GateVerdict string

// Gate verdicts.
const (
	GatePass      GateVerdict = "pass"
	GateFail      GateVerdict = "fail"
	GateEscalated GateVerdict = "escalated"
)

// Valid reports whether v is a known verdict.
func (v GateVerdict) Valid() bool { return v == GatePass || v == GateFail || v == GateEscalated }

// GateResult is the outcome of one gate StepRun; the commit it judged is the
// StepRun's CommitSHA.
type GateResult struct {
	ID        uuid.UUID
	StepRunID uuid.UUID
	Type      GateType
	Policy    GatePolicy
	Verdict   GateVerdict
	Details   json.RawMessage // per gate type; for command gates, CommandGateDetails
	CreatedAt time.Time
}

// CommandResult is one command of a command gate, as the pod status recorded it.
type CommandResult struct {
	Command  string `json:"command"`
	ExitCode *int   `json:"exitCode"` // nil when the command never ran
	Reason   string `json:"reason,omitempty"`
	LogTail  string `json:"logTail,omitempty"`
	// Repo names the repository the command ran in, for a gate across several (M15, D175).
	Repo string `json:"repo,omitempty"`
	// Suite names the suite the command belongs to, for a gate that runs named
	// suites (M20, D243).
	Suite string `json:"suite,omitempty"`
}

// SuiteVerdict is how one suite of a command gate ended (M20, D243).
type SuiteVerdict string

// Verdicts of a suite. Skipped is a suite the gate selected but did not run
// (its paths were not touched); NotRun one that should have run and did not,
// because the gate could not (the checkout failed, an earlier suite's failure
// ended the pod's commands).
const (
	SuitePassed  SuiteVerdict = "passed"
	SuiteFailed  SuiteVerdict = "failed"
	SuiteSkipped SuiteVerdict = "skipped"
	SuiteNotRun  SuiteVerdict = "not-run"
)

// SuiteResult is one suite of a command gate that runs named suites, over every
// repository it ran in (M20, D243).
type SuiteResult struct {
	Name    string       `json:"name"`
	Verdict SuiteVerdict `json:"verdict"`
	// Reason says why: the failing command, the reason a suite was skipped or not run.
	Reason string `json:"reason,omitempty"`
}

// StatusContextPrefix starts the context of every commit status Frankie sets:
// frankie/preview (D151) and frankie/<suite> (M20, D243). A check Frankie sets
// itself is never evidence that a repository's own CI passed.
const StatusContextPrefix = "frankie/"

// SuiteStatusContext is the commit status context of a suite.
func SuiteStatusContext(suite string) string { return StatusContextPrefix + suite }

// RepoImage is the image a command gate ran one repository's commands in.
type RepoImage struct {
	Repo  string `json:"repo"`
	Image string `json:"image"`
}

// CommandGateDetails is the Details of a command gate result.
type CommandGateDetails struct {
	Image    string          `json:"image"`
	Commands []CommandResult `json:"commands"`
	Error    string          `json:"error,omitempty"` // why the gate could not run the commands
	// ExpectFail: the gate passes when a command fails, e.g. a test that
	// shows a bug before it is fixed (D95).
	ExpectFail bool `json:"expect_fail,omitempty"`
	// Images are the images a gate across several repositories ran each in (M15, D175); Image is the first.
	Images []RepoImage `json:"images,omitempty"`
	// Suites are the suites of a gate that runs named suites, each with its own
	// verdict (M20, D243); empty for a gate that lists commands.
	Suites []SuiteResult `json:"suites,omitempty"`
}

// Passed reports whether every command ran and exited 0 (docs/spec/03: pass =
// all exit 0); for a gate that expects failure, whether a command ran and
// failed (D95).
func (d CommandGateDetails) Passed() bool {
	if d.Error != "" {
		return false
	}
	if len(d.Commands) == 0 {
		// A gate whose suites were all skipped has nothing to run and passes.
		return !d.ExpectFail && d.allSuitesSkipped()
	}
	if d.ExpectFail {
		for _, c := range d.Commands {
			if c.ExitCode != nil && *c.ExitCode != 0 {
				return true
			}
		}
		return false
	}
	for _, c := range d.Commands {
		if c.ExitCode == nil || *c.ExitCode != 0 {
			return false
		}
	}
	return true
}

// NoSuiteRan reports whether the gate selected suites and the change's paths
// skipped every one: nothing ran. For a gate that expects failure that shows
// nothing (M20, D244).
func (d CommandGateDetails) NoSuiteRan() bool {
	return d.Error == "" && len(d.Commands) == 0 && d.allSuitesSkipped()
}

// allSuitesSkipped reports whether the gate selected suites and ran none.
func (d CommandGateDetails) allSuitesSkipped() bool {
	for _, s := range d.Suites {
		if s.Verdict != SuiteSkipped {
			return false
		}
	}
	return len(d.Suites) > 0
}

// ReviewResult is one reviewer's verdict in an agent-verdict gate. Error is set
// instead of the verdict when the reviewer returned none that the contract
// accepts.
type ReviewResult struct {
	Step      string      `json:"step"`
	Role      string      `json:"role"`
	CommitSHA string      `json:"commit"`
	Verdict   GateVerdict `json:"verdict,omitempty"`
	Summary   string      `json:"summary,omitempty"`
	Findings  []Finding   `json:"findings,omitempty"`
	Error     string      `json:"error,omitempty"`
}

// AgentVerdictDetails is the Details of an agent-verdict gate result.
type AgentVerdictDetails struct {
	Require string         `json:"require"` // all, any or majority
	Reviews []ReviewResult `json:"reviews"`
}

// Inconclusive reports a gate that cannot be judged: a reviewer returned no
// valid verdict, or there were no reviews.
func (d AgentVerdictDetails) Inconclusive() bool {
	if len(d.Reviews) == 0 {
		return true
	}
	for _, r := range d.Reviews {
		if r.Error != "" {
			return true
		}
	}
	return false
}

// Passed combines the reviewers' verdicts as Require says (docs/spec/03).
func (d AgentVerdictDetails) Passed() bool {
	if d.Inconclusive() {
		return false
	}
	passes := 0
	for _, r := range d.Reviews {
		if r.Verdict == GatePass {
			passes++
		}
	}
	switch d.Require {
	case "any":
		return passes > 0
	case "majority":
		return 2*passes > len(d.Reviews)
	default: // all
		return passes == len(d.Reviews)
	}
}
