package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// ExecStatus is the lifecycle state shared by Runs and StepRuns.
type ExecStatus string

// Execution statuses.
const (
	ExecPending   ExecStatus = "pending"
	ExecRunning   ExecStatus = "running"
	ExecSucceeded ExecStatus = "succeeded"
	ExecFailed    ExecStatus = "failed"
	ExecCanceled  ExecStatus = "canceled"
)

var execTransitions = map[ExecStatus][]ExecStatus{
	ExecPending:   {ExecRunning, ExecFailed, ExecCanceled},
	ExecRunning:   {ExecSucceeded, ExecFailed, ExecCanceled},
	ExecSucceeded: {},
	ExecFailed:    {},
	ExecCanceled:  {},
}

// Valid reports whether s is a known execution status.
func (s ExecStatus) Valid() bool {
	_, ok := execTransitions[s]
	return ok
}

// Terminal reports whether s is a final status.
func (s ExecStatus) Terminal() bool {
	return s.Valid() && len(execTransitions[s]) == 0
}

// CanTransitionExec reports whether a Run or StepRun may move from one status to another.
func CanTransitionExec(from, to ExecStatus) bool {
	for _, next := range execTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// Run is one execution of a workflow for an issue. A retry creates a new Run.
type Run struct {
	ID uuid.UUID
	// IssueID is the issue the run works on; uuid.Nil for a release's run.
	IssueID uuid.UUID
	// ReleaseID is the release whose agent the run runs (D129); uuid.Nil for
	// an issue's run.
	ReleaseID uuid.UUID
	// PreviewCheckID is the preview check the run is the subject of (D158);
	// uuid.Nil for an issue's or a release's run.
	PreviewCheckID uuid.UUID
	// FlagID is the flag whose rollout the run is (D161); uuid.Nil for any
	// other run.
	FlagID uuid.UUID
	// VerifyRunID is the Verify run whose agent session the run is (D247);
	// uuid.Nil for any other run.
	VerifyRunID        uuid.UUID
	WorkflowSnapshot   json.RawMessage // definition snapshotted at start (invariant 4)
	WorkflowVersion    string
	TemporalWorkflowID string // stable per issue, reused by reruns
	TemporalRunID      string // one execution; unique
	Status             ExecStatus
	LoopCounts         map[string]int // step ID -> loops taken
	// StopRequestedAt and StopRequestedBy: a person stopped the run (D226).
	StopRequestedAt *time.Time
	StopRequestedBy string
	StartedAt       *time.Time
	FinishedAt      *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// StepKind is the kind of workflow step a StepRun executes.
type StepKind string

// Step kinds.
const (
	StepAgent    StepKind = "agent"
	StepGate     StepKind = "gate"
	StepAction   StepKind = "action"
	StepParallel StepKind = "parallel"
)

// Valid reports whether k is a known step kind.
func (k StepKind) Valid() bool {
	switch k {
	case StepAgent, StepGate, StepAction, StepParallel:
		return true
	}
	return false
}

// StepRun is one attempt at one workflow step within a Run.
type StepRun struct {
	ID        uuid.UUID
	RunID     uuid.UUID
	StepID    string
	Attempt   int
	Kind      StepKind
	Status    ExecStatus
	PodName   string
	CommitSHA string
	// Usage is an agent session's model usage (D53).
	Usage      Usage
	StartedAt  *time.Time
	FinishedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// Role is an agent step's role name, set when its pod is ready (M21, D275).
	Role string
	// Resources is what an agent step's pod used, nil when nothing was measured.
	Resources *StepResources
	// Startup is how the step's pod came up.
	Startup StepStartup
}

// StepResources is what an agent step's pod used between the start of its
// session and its end, as the runner measured in its own cgroup (M21, D275).
// A value of zero is a value the runner could not read.
type StepResources struct {
	PeakMemoryBytes   int64
	CPUSeconds        float64
	PeakCPUMillicores int
}

// IsZero reports whether nothing was measured.
func (r StepResources) IsZero() bool { return r == StepResources{} }

// StepStartup is the times an agent step's pod came up, in order: the pod
// created, scheduled to a node, ready (its container started), then the
// session's first event (M21, D275). The pod's times are the Kubernetes API's,
// in whole seconds; a time that was not observed is nil.
type StepStartup struct {
	PodCreatedAt   *time.Time
	PodScheduledAt *time.Time
	PodReadyAt     *time.Time
	FirstOutputAt  *time.Time
}

// Usage is model usage: cost as the LLM gateway recorded it, tokens as the
// harness reported them (D53). InputTokens counts all input, including what
// the model read from or wrote to its prompt cache.
type Usage struct {
	CostUSD      float64
	InputTokens  int64
	OutputTokens int64
}
