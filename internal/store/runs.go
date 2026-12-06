package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// NewRun is the input for CreateRun. A Run belongs to an issue, to a release
// whose agent it runs (D129), to a preview check (D158) or to a flag whose
// rollout it is (D161): exactly one is set.
type NewRun struct {
	IssueID            uuid.UUID
	ReleaseID          uuid.UUID
	PreviewCheckID     uuid.UUID
	FlagID             uuid.UUID
	VerifyRunID        uuid.UUID
	WorkflowSnapshot   json.RawMessage
	WorkflowVersion    string
	TemporalWorkflowID string
	TemporalRunID      string // optional; unique when set
}

// CreateRun inserts a pending Run. It returns ErrConflict if the issue already has an
// active (pending or running) Run, or if the Temporal run ID is taken.
func (s *Store) CreateRun(ctx context.Context, in NewRun) (domain.Run, error) {
	return createRun(ctx, s.q, in)
}

// subjects counts what in says the run belongs to.
func subjects(in NewRun) int {
	n := 0
	for _, id := range []uuid.UUID{in.IssueID, in.ReleaseID, in.PreviewCheckID, in.FlagID, in.VerifyRunID} {
		if id != uuid.Nil {
			n++
		}
	}
	return n
}

func createRun(ctx context.Context, q *db.Queries, in NewRun) (domain.Run, error) {
	switch {
	case subjects(in) != 1:
		return domain.Run{}, errors.New("store: create run: a run belongs to exactly one issue, release, preview check, flag or Verify run")
	case !json.Valid(in.WorkflowSnapshot):
		return domain.Run{}, errors.New("store: create run: workflow snapshot is not valid JSON")
	case in.WorkflowVersion == "":
		return domain.Run{}, errors.New("store: create run: empty workflow version")
	case in.TemporalWorkflowID == "":
		return domain.Run{}, errors.New("store: create run: empty temporal workflow id")
	}
	row, err := q.CreateRun(ctx, db.CreateRunParams{
		ID:                 domain.NewID(),
		IssueID:            optionalID(in.IssueID),
		ReleaseID:          optionalID(in.ReleaseID),
		PreviewCheckID:     optionalID(in.PreviewCheckID),
		FlagID:             optionalID(in.FlagID),
		VerifyRunID:        optionalID(in.VerifyRunID),
		WorkflowSnapshot:   in.WorkflowSnapshot,
		WorkflowVersion:    in.WorkflowVersion,
		TemporalWorkflowID: in.TemporalWorkflowID,
		TemporalRunID:      nonEmpty(in.TemporalRunID),
	})
	if err != nil {
		return domain.Run{}, mapErr("create run", err)
	}
	return runFromRow(row)
}

// GetRun returns a Run by ID.
func (s *Store) GetRun(ctx context.Context, id uuid.UUID) (domain.Run, error) {
	row, err := s.q.GetRun(ctx, id)
	if err != nil {
		return domain.Run{}, mapErr("get run", err)
	}
	return runFromRow(row)
}

// GetRunByTemporalRunID returns the Run created by one Temporal execution.
func (s *Store) GetRunByTemporalRunID(ctx context.Context, temporalRunID string) (domain.Run, error) {
	row, err := s.q.GetRunByTemporalRunID(ctx, &temporalRunID)
	if err != nil {
		return domain.Run{}, mapErr("get run by temporal run id", err)
	}
	return runFromRow(row)
}

// GetActiveRunForIssue returns the issue's pending or running Run, or ErrNotFound.
func (s *Store) GetActiveRunForIssue(ctx context.Context, issueID uuid.UUID) (domain.Run, error) {
	row, err := s.q.GetActiveRunForIssue(ctx, issueID)
	if err != nil {
		return domain.Run{}, mapErr("get active run", err)
	}
	return runFromRow(row)
}

// TransitionRun moves a Run between statuses with the same contract as TransitionIssue.
// Entering running stamps started_at; entering a terminal status stamps finished_at.
func (s *Store) TransitionRun(ctx context.Context, id uuid.UUID, from, to domain.ExecStatus) (domain.Run, error) {
	if !domain.CanTransitionExec(from, to) {
		return domain.Run{}, fmt.Errorf("store: run %s: %w: %s -> %s", id, domain.ErrInvalidTransition, from, to)
	}
	var out domain.Run
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.TransitionRun(ctx, db.TransitionRunParams{ID: id, FromStatus: string(from), ToStatus: string(to)})
		if err != nil {
			return mapErr("transition run", err)
		}
		if out, err = runFromRow(row); err != nil {
			return err
		}
		return appendStateChange(ctx, q, &id, nil, domain.StateChange{Entity: "run", ID: id, From: string(from), To: string(to)})
	})
	if errors.Is(err, ErrNotFound) {
		current, getErr := s.GetRun(ctx, id)
		if getErr != nil {
			return domain.Run{}, getErr
		}
		if current.Status == to {
			return current, nil
		}
		return domain.Run{}, fmt.Errorf("store: run %s: %w: expected %s, found %s", id, ErrConflict, from, current.Status)
	}
	return out, err
}

// SetRunLoopCount records that a gate has looped back loops times in this Run.
// Setting the count (not incrementing it) keeps a retried Activity idempotent.
func (s *Store) SetRunLoopCount(ctx context.Context, id uuid.UUID, gateStepID string, loops int) (domain.Run, error) {
	if gateStepID == "" || loops < 0 {
		return domain.Run{}, fmt.Errorf("store: run %s: invalid loop count %q=%d", id, gateStepID, loops)
	}
	row, err := s.q.SetRunLoopCount(ctx, db.SetRunLoopCountParams{ID: id, StepID: gateStepID, Loops: int32(loops)}) //nolint:gosec // bounded by MaxLoopsLimit
	if err != nil {
		return domain.Run{}, mapErr("set run loop count", err)
	}
	return runFromRow(row)
}

// NewStepRun is the input for CreateStepRun.
type NewStepRun struct {
	RunID   uuid.UUID
	StepID  string
	Attempt int
	Kind    domain.StepKind
}

// CreateStepRun inserts a pending StepRun. A repeated (run, step, attempt) returns ErrConflict.
func (s *Store) CreateStepRun(ctx context.Context, in NewStepRun) (domain.StepRun, error) {
	switch {
	case !in.Kind.Valid():
		return domain.StepRun{}, fmt.Errorf("store: create step run: unknown kind %q", in.Kind)
	case in.StepID == "":
		return domain.StepRun{}, errors.New("store: create step run: empty step id")
	case in.Attempt < 1:
		return domain.StepRun{}, fmt.Errorf("store: create step run: attempt %d < 1", in.Attempt)
	}
	row, err := s.q.CreateStepRun(ctx, db.CreateStepRunParams{
		ID:      domain.NewID(),
		RunID:   in.RunID,
		StepID:  in.StepID,
		Attempt: int32(in.Attempt),
		Kind:    string(in.Kind),
	})
	if err != nil {
		return domain.StepRun{}, mapErr("create step run", err)
	}
	return stepRunFromRow(row), nil
}

// GetStepRun returns a StepRun by ID.
func (s *Store) GetStepRun(ctx context.Context, id uuid.UUID) (domain.StepRun, error) {
	row, err := s.q.GetStepRun(ctx, id)
	if err != nil {
		return domain.StepRun{}, mapErr("get step run", err)
	}
	return stepRunFromRow(row), nil
}

// Waits says what a step execution waits for: a person (M5.1) or its image (D93).
type Waits string

// What a step can wait for.
const (
	WaitsForApproval       Waits = "approval"         // a human gate's decision
	WaitsForAnswer         Waits = "answer"           // an answer to an ask-human question
	WaitsForToolchainImage Waits = "toolchain-image"  // its toolchain image's build
	WaitsForDependencies   Waits = "dependency-image" // its dependency image's build
)

// ListRunWaits returns, for each step execution of the run that waits, what
// it waits for: a pending human gate decision, a pending ask-human answer, or
// the build of its image.
func (s *Store) ListRunWaits(ctx context.Context, runID uuid.UUID) (map[uuid.UUID]Waits, error) {
	rows, err := s.q.ListRunWaits(ctx, runID)
	if err != nil {
		return nil, mapErr("list run waits", err)
	}
	out := make(map[uuid.UUID]Waits, len(rows))
	for _, r := range rows {
		out[r.StepRunID] = Waits(r.WaitsFor)
	}
	return out, nil
}

// ListStepRuns returns a Run's StepRuns in creation order.
func (s *Store) ListStepRuns(ctx context.Context, runID uuid.UUID) ([]domain.StepRun, error) {
	rows, err := s.q.ListStepRuns(ctx, runID)
	if err != nil {
		return nil, mapErr("list step runs", err)
	}
	out := make([]domain.StepRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, stepRunFromRow(r))
	}
	return out, nil
}

// TransitionStepRun moves a StepRun between statuses and records a state_change event on
// its Run's stream (FR-WF-7), with the same contract as TransitionIssue. A
// final status expires the StepRun's unanswered questions.
func (s *Store) TransitionStepRun(ctx context.Context, id uuid.UUID, from, to domain.ExecStatus) (domain.StepRun, error) {
	if !domain.CanTransitionExec(from, to) {
		return domain.StepRun{}, fmt.Errorf("store: step run %s: %w: %s -> %s", id, domain.ErrInvalidTransition, from, to)
	}
	var out domain.StepRun
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.TransitionStepRun(ctx, db.TransitionStepRunParams{ID: id, FromStatus: string(from), ToStatus: string(to)})
		if err != nil {
			return mapErr("transition step run", err)
		}
		out = stepRunFromRow(row)
		// A finished session takes no more answers (D55).
		if to.Terminal() {
			if _, err := q.ExpireStepRunQuestions(ctx, id); err != nil {
				return mapErr("expire questions", err)
			}
		}
		return appendStateChange(ctx, q, &row.RunID, &id, domain.StateChange{Entity: "step_run", ID: id, From: string(from), To: string(to)})
	})
	if errors.Is(err, ErrNotFound) {
		current, getErr := s.GetStepRun(ctx, id)
		if getErr != nil {
			return domain.StepRun{}, getErr
		}
		if current.Status == to {
			return current, nil
		}
		return domain.StepRun{}, fmt.Errorf("store: step run %s: %w: expected %s, found %s", id, ErrConflict, from, current.Status)
	}
	return out, err
}

// SetStepRunPod records the pod executing a StepRun.
func (s *Store) SetStepRunPod(ctx context.Context, id uuid.UUID, podName string) (domain.StepRun, error) {
	row, err := s.q.SetStepRunPod(ctx, db.SetStepRunPodParams{ID: id, PodName: &podName})
	if err != nil {
		return domain.StepRun{}, mapErr("set step run pod", err)
	}
	return stepRunFromRow(row), nil
}

// StepStartupRecord is what is known of an agent step's pod once it is ready
// (M21, D275). An empty Role or a nil time keeps what the step has.
type StepStartupRecord struct {
	Role                                     string
	Node                                     string
	PodCreatedAt, PodScheduledAt, PodReadyAt *time.Time
}

// SetStepRunStartup records an agent step's role and its pod's times.
func (s *Store) SetStepRunStartup(ctx context.Context, id uuid.UUID, in StepStartupRecord) (domain.StepRun, error) {
	var role *string
	if in.Role != "" {
		role = &in.Role
	}
	var node *string
	if in.Node != "" {
		node = &in.Node
	}
	row, err := s.q.SetStepRunStartup(ctx, db.SetStepRunStartupParams{ID: id, Role: role, NodeName: node,
		PodCreatedAt: in.PodCreatedAt, PodScheduledAt: in.PodScheduledAt, PodReadyAt: in.PodReadyAt})
	if err != nil {
		return domain.StepRun{}, mapErr("set step run startup", err)
	}
	return stepRunFromRow(row), nil
}

// SetStepRunFirstOutput records the time of the session's first event; the
// first one recorded stays, so a retried session does not move it.
func (s *Store) SetStepRunFirstOutput(ctx context.Context, id uuid.UUID, at time.Time) (domain.StepRun, error) {
	row, err := s.q.SetStepRunFirstOutput(ctx, db.SetStepRunFirstOutputParams{ID: id, FirstOutputAt: at})
	if err != nil {
		return domain.StepRun{}, mapErr("set step run first output", err)
	}
	return stepRunFromRow(row), nil
}

// SetStepRunResources records what a step's pod used. A measure of zero is one
// the runner could not read, and is stored as null.
func (s *Store) SetStepRunResources(ctx context.Context, id uuid.UUID, r domain.StepResources) (domain.StepRun, error) {
	p := db.SetStepRunResourcesParams{ID: id}
	if r.PeakMemoryBytes > 0 {
		p.PeakMemoryBytes = &r.PeakMemoryBytes
	}
	if r.CPUSeconds > 0 {
		p.CpuSeconds = &r.CPUSeconds
	}
	if r.PeakCPUMillicores > 0 {
		m := int32(min(r.PeakCPUMillicores, math.MaxInt32)) //nolint:gosec // clamped
		p.PeakCpuMillicores = &m
	}
	row, err := s.q.SetStepRunResources(ctx, p)
	if err != nil {
		return domain.StepRun{}, mapErr("set step run resources", err)
	}
	return stepRunFromRow(row), nil
}

// SetStepRunCommit records the commit a StepRun pushed.
func (s *Store) SetStepRunCommit(ctx context.Context, id uuid.UUID, sha string) (domain.StepRun, error) {
	row, err := s.q.SetStepRunCommit(ctx, db.SetStepRunCommitParams{ID: id, CommitSha: &sha})
	if err != nil {
		return domain.StepRun{}, mapErr("set step run commit", err)
	}
	return stepRunFromRow(row), nil
}

// AddStepRunUsage adds a session's model usage to its StepRun; a retried
// session's attempts each add their own.
func (s *Store) AddStepRunUsage(ctx context.Context, id uuid.UUID, u domain.Usage) (domain.StepRun, error) {
	row, err := s.q.AddStepRunUsage(ctx, db.AddStepRunUsageParams{ID: id, CostUsd: u.CostUSD, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens})
	if err != nil {
		return domain.StepRun{}, mapErr("add step run usage", err)
	}
	return stepRunFromRow(row), nil
}

// ListReleaseRuns returns the runs of a release's agent (D129), newest first.
func (s *Store) ListReleaseRuns(ctx context.Context, releaseID uuid.UUID) ([]domain.Run, error) {
	rows, err := s.q.ListReleaseRuns(ctx, &releaseID)
	if err != nil {
		return nil, mapErr("list release runs", err)
	}
	runs := make([]domain.Run, 0, len(rows))
	for _, row := range rows {
		r, err := runFromRow(row)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, nil
}

// ReleaseRun returns the newest run of in.ReleaseID, creating it from in when
// the release has none. Concurrent calls for one release get the same run.
func (s *Store) ReleaseRun(ctx context.Context, in NewRun) (domain.Run, error) {
	if in.ReleaseID == uuid.Nil || subjects(in) != 1 {
		return domain.Run{}, errors.New("store: release run: needs a release and no issue")
	}
	var run domain.Run
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockRelease(ctx, in.ReleaseID); err != nil {
			return mapErr("lock release", err)
		}
		rows, err := q.ListReleaseRuns(ctx, &in.ReleaseID)
		if err != nil {
			return mapErr("list release runs", err)
		}
		if len(rows) > 0 {
			run, err = runFromRow(rows[0])
			return err
		}
		run, err = createRun(ctx, q, in)
		return err
	})
	return run, err
}

// ReleaseSpend is what a release's agent sessions have spent on models so
// far (D129).
func (s *Store) ReleaseSpend(ctx context.Context, releaseID uuid.UUID) (float64, error) {
	spent, err := s.q.ReleaseSpend(ctx, &releaseID)
	if err != nil {
		return 0, mapErr("release spend", err)
	}
	return spent, nil
}

// IssueSpend is what all runs of an issue have spent on models so far.
func (s *Store) IssueSpend(ctx context.Context, issueID uuid.UUID) (float64, error) {
	spent, err := s.q.IssueSpend(ctx, issueID)
	if err != nil {
		return 0, mapErr("issue spend", err)
	}
	return spent, nil
}

func runFromRow(r db.Run) (domain.Run, error) {
	loops := map[string]int{}
	if err := json.Unmarshal(r.LoopCounts, &loops); err != nil {
		return domain.Run{}, fmt.Errorf("store: run %s: decode loop_counts: %w", r.ID, err)
	}
	return domain.Run{
		ID:                 r.ID,
		IssueID:            derefID(r.IssueID),
		ReleaseID:          derefID(r.ReleaseID),
		PreviewCheckID:     derefID(r.PreviewCheckID),
		FlagID:             derefID(r.FlagID),
		VerifyRunID:        derefID(r.VerifyRunID),
		WorkflowSnapshot:   r.WorkflowSnapshot,
		WorkflowVersion:    r.WorkflowVersion,
		TemporalWorkflowID: r.TemporalWorkflowID,
		TemporalRunID:      deref(r.TemporalRunID),
		Status:             domain.ExecStatus(r.Status),
		LoopCounts:         loops,
		StopRequestedAt:    r.StopRequestedAt,
		StopRequestedBy:    deref(r.StopRequestedBy),
		StartedAt:          r.StartedAt,
		FinishedAt:         r.FinishedAt,
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
	}, nil
}

func stepRunFromRow(r db.StepRun) domain.StepRun {
	return domain.StepRun{
		ID:         r.ID,
		RunID:      r.RunID,
		StepID:     r.StepID,
		Attempt:    int(r.Attempt),
		Kind:       domain.StepKind(r.Kind),
		Status:     domain.ExecStatus(r.Status),
		PodName:    deref(r.PodName),
		CommitSHA:  deref(r.CommitSha),
		Usage:      domain.Usage{CostUSD: r.CostUsd, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens},
		StartedAt:  r.StartedAt,
		FinishedAt: r.FinishedAt,
		CreatedAt:  r.CreatedAt,
		UpdatedAt:  r.UpdatedAt,
		Role:       deref(r.Role),
		Resources:  stepResourcesFromRow(r),
		Startup: domain.StepStartup{PodCreatedAt: r.PodCreatedAt, PodScheduledAt: r.PodScheduledAt,
			PodReadyAt: r.PodReadyAt, FirstOutputAt: r.FirstOutputAt},
	}
}

// stepResourcesFromRow is nil when the row has no measurement.
func stepResourcesFromRow(r db.StepRun) *domain.StepResources {
	if r.PeakMemoryBytes == nil && r.CpuSeconds == nil && r.PeakCpuMillicores == nil {
		return nil
	}
	out := &domain.StepResources{}
	if r.PeakMemoryBytes != nil {
		out.PeakMemoryBytes = *r.PeakMemoryBytes
	}
	if r.CpuSeconds != nil {
		out.CPUSeconds = *r.CpuSeconds
	}
	if r.PeakCpuMillicores != nil {
		out.PeakCPUMillicores = int(*r.PeakCpuMillicores)
	}
	return out
}

// RunSummary is a run with its issue, for listings.
type RunSummary struct {
	ID         uuid.UUID
	Status     domain.ExecStatus
	IssueKey   string
	IssueTitle string
	// ReleaseID is set for a release run (D129), which has no issue;
	// ReleaseSHA and ReleaseVersion name its release.
	ReleaseID      *uuid.UUID `json:",omitempty"`
	ReleaseSHA     string     `json:",omitempty"`
	ReleaseVersion string     `json:",omitempty"`
	// PreviewCheckID is set for the run of a preview check (D158), which has
	// no issue; the rest names its change request.
	PreviewCheckID     *uuid.UUID `json:",omitempty"`
	PreviewCheckRepo   string     `json:",omitempty"`
	PreviewCheckNumber int        `json:",omitempty"`
	PreviewCheckTitle  string     `json:",omitempty"`
	PreviewCheckURL    string     `json:",omitempty"`
	// VerifyRunID is set for the agent run of a Verify run (M20, D217); the
	// target names what it verified.
	VerifyRunID  *uuid.UUID `json:",omitempty"`
	VerifyTarget string     `json:",omitempty"`
	CreatedAt    time.Time
	StartedAt    *time.Time
	FinishedAt   *time.Time
	// CostUSD is what the run's sessions spent on models (D53).
	CostUSD float64
}

// ListRecentRuns returns the newest runs first.
func (s *Store) ListRecentRuns(ctx context.Context, limit int) ([]RunSummary, error) {
	rows, err := s.q.ListRecentRuns(ctx, int32(min(max(limit, 1), 500)))
	if err != nil {
		return nil, mapErr("list recent runs", err)
	}
	out := make([]RunSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, runSummary(r))
	}
	return out, nil
}

// ListRecentRunsIn is ListRecentRuns limited to the runs that belong to one of
// the projects (D187); see RunProjects for what a run belongs to.
func (s *Store) ListRecentRunsIn(ctx context.Context, projectIDs []uuid.UUID, limit int) ([]RunSummary, error) {
	rows, err := s.q.ListRecentRunsIn(ctx, db.ListRecentRunsInParams{ProjectIds: projectIDs, MaxRuns: int32(min(max(limit, 1), 500))})
	if err != nil {
		return nil, mapErr("list recent runs in projects", err)
	}
	out := make([]RunSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, runSummary(db.ListRecentRunsRow(r)))
	}
	return out, nil
}

// RunProjects maps each run to the projects it belongs to (D187): the project
// of its issue, release or flag; for a preview check's run the projects that
// link the checked repository. A run no project owns is absent.
func (s *Store) RunProjects(ctx context.Context, runIDs ...uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	rows, err := s.q.RunProjects(ctx, runIDs)
	if err != nil {
		return nil, mapErr("run projects", err)
	}
	out := map[uuid.UUID][]uuid.UUID{}
	for _, r := range rows {
		out[r.RunID] = append(out[r.RunID], r.ProjectID)
	}
	return out, nil
}

// GetRunSummary returns one run as ListRecentRuns lists it (D143).
func (s *Store) GetRunSummary(ctx context.Context, id uuid.UUID) (RunSummary, error) {
	r, err := s.q.GetRunSummary(ctx, id)
	if err != nil {
		return RunSummary{}, mapErr("get run summary", err)
	}
	return runSummary(db.ListRecentRunsRow(r)), nil
}

func runSummary(r db.ListRecentRunsRow) RunSummary {
	return RunSummary{ID: r.ID, Status: domain.ExecStatus(r.Status), IssueKey: r.IssueKey, IssueTitle: r.IssueTitle,
		ReleaseID: r.ReleaseID, ReleaseSHA: r.ReleaseSha, ReleaseVersion: r.ReleaseVersion,
		PreviewCheckID: r.PreviewCheckID, PreviewCheckRepo: r.PreviewCheckRepo, PreviewCheckNumber: int(r.PreviewCheckNumber),
		PreviewCheckTitle: r.PreviewCheckTitle, PreviewCheckURL: r.PreviewCheckUrl, VerifyRunID: r.VerifyRunID, VerifyTarget: r.VerifyTarget, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, CostUSD: r.CostUsd}
}
