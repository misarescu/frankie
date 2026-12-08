package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/db"
)

// VerifyRun is a Verify run (M20, D217, D247): an agent drives a deployed
// target like a user and reports what it finds.
type VerifyRun struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	// Target is the name of a target in the project's verify config.
	Target  string
	Trigger domain.VerifyTrigger
	// ReleaseID is the release whose passing stage triggered the run, or
	// uuid.Nil.
	ReleaseID uuid.UUID
	// MapSHA is the commit of the feature map the run read; empty until known.
	MapSHA string
	Status domain.VerifyRunStatus
	// Summary says why the run ended as it did.
	Summary string
	// Report is the verifier's verify-report result as JSON, nil until the run
	// ends with one.
	Report             json.RawMessage
	BudgetUSD          float64
	TemporalWorkflowID string
	// RequestedBy is the person who started an on-demand run.
	RequestedBy string
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

// NewVerifyRun is the input to CreateVerifyRun.
type NewVerifyRun struct {
	// ID may be set when the run's workflow ID is built from it (verify/<id>);
	// a nil ID is generated.
	ID        uuid.UUID
	ProjectID uuid.UUID
	Target    string
	Trigger   domain.VerifyTrigger
	// ReleaseID is set for a run the release triggered.
	ReleaseID          uuid.UUID
	MapSHA             string
	BudgetUSD          float64
	TemporalWorkflowID string
	RequestedBy        string
}

// FinishVerifyRun is the input to FinishVerifyRun: the end status, a summary
// and the report when the agent returned one.
type FinishVerifyRun struct {
	ID      uuid.UUID
	Status  domain.VerifyRunStatus
	Summary string
	Report  json.RawMessage
}

func verifyRunFromDB(r db.VerifyRun) VerifyRun {
	return VerifyRun{ID: r.ID, ProjectID: r.ProjectID, Target: r.Target, Trigger: domain.VerifyTrigger(r.Trigger),
		ReleaseID: derefID(r.ReleaseID), MapSHA: r.MapSha, Status: domain.VerifyRunStatus(r.Status), Summary: r.Summary,
		Report: r.Report, BudgetUSD: r.BudgetUsd, TemporalWorkflowID: r.TemporalWorkflowID, RequestedBy: r.RequestedBy,
		CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt}
}

func verifyRunsFromDB(rows []db.VerifyRun) []VerifyRun {
	out := make([]VerifyRun, len(rows))
	for i, r := range rows {
		out[i] = verifyRunFromDB(r)
	}
	return out
}

// CreateVerifyRun records a queued run.
func (s *Store) CreateVerifyRun(ctx context.Context, in NewVerifyRun) (VerifyRun, error) {
	switch {
	case in.ProjectID == uuid.Nil || in.Target == "":
		return VerifyRun{}, errors.New("store: create verify run: needs a project and a target")
	case !validVerifyTrigger(in.Trigger):
		return VerifyRun{}, fmt.Errorf("store: create verify run: unknown trigger %q", in.Trigger)
	}
	id := in.ID
	if id == uuid.Nil {
		id = domain.NewID()
	}
	row, err := s.q.CreateVerifyRun(ctx, db.CreateVerifyRunParams{ID: id, ProjectID: in.ProjectID, Target: in.Target,
		Trigger: string(in.Trigger), ReleaseID: optionalID(in.ReleaseID), MapSha: in.MapSHA, BudgetUsd: in.BudgetUSD,
		TemporalWorkflowID: in.TemporalWorkflowID, RequestedBy: in.RequestedBy})
	if err != nil {
		return VerifyRun{}, mapErr("create verify run", err)
	}
	return verifyRunFromDB(row), nil
}

func validVerifyTrigger(t domain.VerifyTrigger) bool {
	switch t {
	case domain.VerifyTriggerSchedule, domain.VerifyTriggerRelease, domain.VerifyTriggerOnDemand, domain.VerifyTriggerProve:
		return true
	}
	return false
}

// GetVerifyRun loads a run by id.
func (s *Store) GetVerifyRun(ctx context.Context, id uuid.UUID) (VerifyRun, error) {
	row, err := s.q.GetVerifyRun(ctx, id)
	if err != nil {
		return VerifyRun{}, mapErr("get verify run", err)
	}
	return verifyRunFromDB(row), nil
}

// StartVerifyRun moves a queued run to running and stamps started_at once. A
// run that is already running is returned as it is, so a retried activity is
// harmless; a run that is over is returned as it is.
func (s *Store) StartVerifyRun(ctx context.Context, id uuid.UUID) (VerifyRun, error) {
	row, err := s.q.StartVerifyRun(ctx, id)
	if errors.Is(mapErr("start verify run", err), ErrNotFound) {
		return s.GetVerifyRun(ctx, id)
	}
	if err != nil {
		return VerifyRun{}, mapErr("start verify run", err)
	}
	return verifyRunFromDB(row), nil
}

// SetVerifyRunMapSHA records the feature map commit a run that is not over
// read.
func (s *Store) SetVerifyRunMapSHA(ctx context.Context, id uuid.UUID, sha string) (VerifyRun, error) {
	row, err := s.q.SetVerifyRunMapSHA(ctx, db.SetVerifyRunMapSHAParams{ID: id, MapSha: sha})
	if err != nil {
		return VerifyRun{}, mapErr("set verify run map sha", err)
	}
	return verifyRunFromDB(row), nil
}

// SetVerifyRunBudget records the budget a run that is not over resolved.
func (s *Store) SetVerifyRunBudget(ctx context.Context, id uuid.UUID, budgetUSD float64) (VerifyRun, error) {
	row, err := s.q.SetVerifyRunBudget(ctx, db.SetVerifyRunBudgetParams{ID: id, BudgetUsd: budgetUSD})
	if err != nil {
		return VerifyRun{}, mapErr("set verify run budget", err)
	}
	return verifyRunFromDB(row), nil
}

// FinishVerifyRun ends a run that is not over with a terminal status. A run
// that is over is returned as it is, so a retried activity records the end
// once.
func (s *Store) FinishVerifyRun(ctx context.Context, in FinishVerifyRun) (VerifyRun, error) {
	if !in.Status.Terminal() {
		return VerifyRun{}, fmt.Errorf("store: finish verify run: %q is not an end status", in.Status)
	}
	if len(in.Report) > 0 && !json.Valid(in.Report) {
		return VerifyRun{}, errors.New("store: finish verify run: report is not valid JSON")
	}
	row, err := s.q.FinishVerifyRun(ctx, db.FinishVerifyRunParams{ID: in.ID, Status: string(in.Status), Summary: in.Summary, Report: nonEmptyJSON(in.Report)})
	if errors.Is(mapErr("finish verify run", err), ErrNotFound) {
		return s.GetVerifyRun(ctx, in.ID)
	}
	if err != nil {
		return VerifyRun{}, mapErr("finish verify run", err)
	}
	return verifyRunFromDB(row), nil
}

func nonEmptyJSON(b json.RawMessage) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

// ListVerifyRuns lists a project's runs, newest first, of one target when
// target is not empty; limit caps the list (200 when not positive).
func (s *Store) ListVerifyRuns(ctx context.Context, projectID uuid.UUID, target string, limit int) ([]VerifyRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := s.q.ListVerifyRuns(ctx, db.ListVerifyRunsParams{ProjectID: projectID, Target: target, MaxRuns: int32(limit)})
	if err != nil {
		return nil, mapErr("list verify runs", err)
	}
	return verifyRunsFromDB(rows), nil
}

// LatestReleaseVerifyRun returns the newest run of a project's target that a
// release started, whatever its status (D281); ErrNotFound when the release
// started none.
func (s *Store) LatestReleaseVerifyRun(ctx context.Context, projectID uuid.UUID, target string, releaseID uuid.UUID) (VerifyRun, error) {
	row, err := s.q.LatestReleaseVerifyRun(ctx, db.LatestReleaseVerifyRunParams{ProjectID: projectID, Target: target, ReleaseID: releaseID})
	if err != nil {
		return VerifyRun{}, mapErr("latest release verify run", err)
	}
	return verifyRunFromDB(row), nil
}

// LatestVerifyRuns returns the newest run of each of a project's targets,
// ordered by target name.
func (s *Store) LatestVerifyRuns(ctx context.Context, projectID uuid.UUID) ([]VerifyRun, error) {
	rows, err := s.q.LatestVerifyRuns(ctx, projectID)
	if err != nil {
		return nil, mapErr("latest verify runs", err)
	}
	return verifyRunsFromDB(rows), nil
}

// ListActiveVerifyRuns lists a project's runs that are queued or running,
// oldest first, of one target when target is not empty.
func (s *Store) ListActiveVerifyRuns(ctx context.Context, projectID uuid.UUID, target string) ([]VerifyRun, error) {
	rows, err := s.q.ListActiveVerifyRuns(ctx, db.ListActiveVerifyRunsParams{ProjectID: projectID, Target: target})
	if err != nil {
		return nil, mapErr("list active verify runs", err)
	}
	return verifyRunsFromDB(rows), nil
}

// ListVerifyRunRuns lists the agent runs of a Verify run, newest first.
func (s *Store) ListVerifyRunRuns(ctx context.Context, verifyRunID uuid.UUID) ([]domain.Run, error) {
	rows, err := s.q.ListVerifyRunRuns(ctx, &verifyRunID)
	if err != nil {
		return nil, mapErr("list verify run runs", err)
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

// VerifyRunRun returns the newest agent run of in.VerifyRunID, creating it
// from in when the Verify run has none. Concurrent calls for one Verify run get
// the same run.
func (s *Store) VerifyRunRun(ctx context.Context, in NewRun) (domain.Run, error) {
	if in.VerifyRunID == uuid.Nil || subjects(in) != 1 {
		return domain.Run{}, errors.New("store: verify run run: needs a Verify run and nothing else")
	}
	var run domain.Run
	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockVerifyRun(ctx, in.VerifyRunID); err != nil {
			return mapErr("lock verify run", err)
		}
		rows, err := q.ListVerifyRunRuns(ctx, &in.VerifyRunID)
		if err != nil {
			return mapErr("list verify run runs", err)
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

// VerifyRunSpend is what a Verify run's agent steps spent on models.
func (s *Store) VerifyRunSpend(ctx context.Context, verifyRunID uuid.UUID) (float64, error) {
	spent, err := s.q.VerifyRunSpend(ctx, &verifyRunID)
	if err != nil {
		return 0, mapErr("verify run spend", err)
	}
	return spent, nil
}

// VerifyEvidence is a file a Verify run saved as evidence; its bytes are in
// the object store under ObjectKey (D216).
type VerifyEvidence struct {
	ID          uuid.UUID
	VerifyRunID uuid.UUID
	ObjectKey   string
	Kind        domain.EvidenceKind
	ContentType string
	SizeBytes   int64
	Caption     string
	CreatedAt   time.Time
}

// NewVerifyEvidence is the input to AddVerifyEvidence. ID may be set when the
// object key was built from it; a nil ID is generated.
type NewVerifyEvidence struct {
	ID          uuid.UUID
	VerifyRunID uuid.UUID
	ObjectKey   string
	Kind        domain.EvidenceKind
	ContentType string
	SizeBytes   int64
	Caption     string
}

func verifyEvidenceFromDB(r db.VerifyEvidence) VerifyEvidence {
	return VerifyEvidence{ID: r.ID, VerifyRunID: r.VerifyRunID, ObjectKey: r.ObjectKey, Kind: domain.EvidenceKind(r.Kind),
		ContentType: r.ContentType, SizeBytes: r.SizeBytes, Caption: r.Caption, CreatedAt: r.CreatedAt}
}

// AddVerifyEvidence records a piece of evidence of a run.
func (s *Store) AddVerifyEvidence(ctx context.Context, in NewVerifyEvidence) (VerifyEvidence, error) {
	switch {
	case !in.Kind.Valid():
		return VerifyEvidence{}, fmt.Errorf("store: add verify evidence: unknown kind %q", in.Kind)
	case in.ObjectKey == "":
		return VerifyEvidence{}, errors.New("store: add verify evidence: empty object key")
	}
	id := in.ID
	if id == uuid.Nil {
		id = domain.NewID()
	}
	row, err := s.q.AddVerifyEvidence(ctx, db.AddVerifyEvidenceParams{ID: id, VerifyRunID: in.VerifyRunID, ObjectKey: in.ObjectKey,
		Kind: string(in.Kind), ContentType: in.ContentType, SizeBytes: in.SizeBytes, Caption: in.Caption})
	if err != nil {
		return VerifyEvidence{}, mapErr("add verify evidence", err)
	}
	return verifyEvidenceFromDB(row), nil
}

// GetVerifyEvidence loads one piece of evidence by id.
func (s *Store) GetVerifyEvidence(ctx context.Context, id uuid.UUID) (VerifyEvidence, error) {
	row, err := s.q.GetVerifyEvidence(ctx, id)
	if err != nil {
		return VerifyEvidence{}, mapErr("get verify evidence", err)
	}
	return verifyEvidenceFromDB(row), nil
}

// ListVerifyEvidence lists a run's evidence in the order it was saved.
func (s *Store) ListVerifyEvidence(ctx context.Context, verifyRunID uuid.UUID) ([]VerifyEvidence, error) {
	rows, err := s.q.ListVerifyEvidence(ctx, verifyRunID)
	if err != nil {
		return nil, mapErr("list verify evidence", err)
	}
	out := make([]VerifyEvidence, len(rows))
	for i, r := range rows {
		out[i] = verifyEvidenceFromDB(r)
	}
	return out, nil
}

// ListVerifyEvidenceByIDs loads the evidence rows a set of proofs cite, in the
// order they were saved (D286).
func (s *Store) ListVerifyEvidenceByIDs(ctx context.Context, ids []uuid.UUID) ([]VerifyEvidence, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.q.ListVerifyEvidenceByIDs(ctx, ids)
	if err != nil {
		return nil, mapErr("list verify evidence by ids", err)
	}
	out := make([]VerifyEvidence, len(rows))
	for i, r := range rows {
		out[i] = verifyEvidenceFromDB(r)
	}
	return out, nil
}

// VerifyFinding is what a Verify run did with one finding of its report: it
// opened an issue or commented on the open one with the same fingerprint.
type VerifyFinding struct {
	ID          uuid.UUID
	VerifyRunID uuid.UUID
	Fingerprint string
	Title       string
	Action      domain.FindingAction
	// IssueID is the issue once intake synced it, else uuid.Nil.
	IssueID uuid.UUID
	// IssueRef is the tracker's reference to the issue.
	IssueRef  string
	CreatedAt time.Time
}

// NewVerifyFinding is the input to AddVerifyFinding.
type NewVerifyFinding struct {
	VerifyRunID uuid.UUID
	Fingerprint string
	Title       string
	Action      domain.FindingAction
	IssueID     uuid.UUID
	IssueRef    string
}

func verifyFindingFromDB(r db.VerifyFinding) VerifyFinding {
	return VerifyFinding{ID: r.ID, VerifyRunID: r.VerifyRunID, Fingerprint: r.Fingerprint, Title: r.Title,
		Action: domain.FindingAction(r.Action), IssueID: derefID(r.IssueID), IssueRef: r.IssueRef, CreatedAt: r.CreatedAt}
}

// AddVerifyFinding records what a run did with a finding. A run files each
// fingerprint once: adding it again returns the row the first call made.
func (s *Store) AddVerifyFinding(ctx context.Context, in NewVerifyFinding) (VerifyFinding, error) {
	switch {
	case in.Action != domain.FindingOpened && in.Action != domain.FindingCommented:
		return VerifyFinding{}, fmt.Errorf("store: add verify finding: unknown action %q", in.Action)
	case in.Fingerprint == "":
		return VerifyFinding{}, errors.New("store: add verify finding: empty fingerprint")
	}
	row, err := s.q.AddVerifyFinding(ctx, db.AddVerifyFindingParams{ID: domain.NewID(), VerifyRunID: in.VerifyRunID,
		Fingerprint: in.Fingerprint, Title: in.Title, Action: string(in.Action), IssueID: optionalID(in.IssueID), IssueRef: in.IssueRef})
	if err != nil {
		return VerifyFinding{}, mapErr("add verify finding", err)
	}
	return verifyFindingFromDB(row), nil
}

// ListVerifyFindings lists what a run did with its findings, in the order it
// did it.
func (s *Store) ListVerifyFindings(ctx context.Context, verifyRunID uuid.UUID) ([]VerifyFinding, error) {
	rows, err := s.q.ListVerifyFindings(ctx, verifyRunID)
	if err != nil {
		return nil, mapErr("list verify findings", err)
	}
	out := make([]VerifyFinding, len(rows))
	for i, r := range rows {
		out[i] = verifyFindingFromDB(r)
	}
	return out, nil
}

// VerifyRunChange is one release issue a Verify run proved (D286). ReleaseID
// is the run's release, uuid.Nil when the run was not for one.
type VerifyRunChange struct {
	ID          uuid.UUID
	VerifyRunID uuid.UUID
	ReleaseID   uuid.UUID
	IssueID     uuid.UUID
	Status      domain.ChangeStatus
	Notes       string
	Steps       []string
	// EvidenceIDs are the run's evidence rows this proof cites.
	EvidenceIDs []uuid.UUID
	// MappedInIssue names the feature-map issue that took this proof, empty
	// until one did.
	MappedInIssue string
	CreatedAt     time.Time
}

// NewVerifyRunChange is the input to RecordVerifyChanges.
type NewVerifyRunChange struct {
	VerifyRunID uuid.UUID
	// ReleaseID is the run's release, uuid.Nil when the run was not for one.
	ReleaseID   uuid.UUID
	IssueID     uuid.UUID
	Status      domain.ChangeStatus
	Notes       string
	Steps       []string
	EvidenceIDs []uuid.UUID
}

func verifyRunChangeFromDB(r db.VerifyRunChange) (VerifyRunChange, error) {
	var steps []string
	if len(r.Steps) > 0 {
		if err := json.Unmarshal(r.Steps, &steps); err != nil {
			return VerifyRunChange{}, fmt.Errorf("store: verify run change %s: steps: %w", r.ID, err)
		}
	}
	return VerifyRunChange{ID: r.ID, VerifyRunID: r.VerifyRunID, ReleaseID: derefID(r.ReleaseID), IssueID: r.IssueID,
		Status: domain.ChangeStatus(r.Status), Notes: r.Notes, Steps: steps, EvidenceIDs: nonNil(r.EvidenceIds),
		MappedInIssue: r.MappedInIssue, CreatedAt: r.CreatedAt}, nil
}

func verifyRunChangesFromDB(rows []db.VerifyRunChange) ([]VerifyRunChange, error) {
	out := make([]VerifyRunChange, len(rows))
	for i, r := range rows {
		c, err := verifyRunChangeFromDB(r)
		if err != nil {
			return nil, err
		}
		out[i] = c
	}
	return out, nil
}

// stepsJSON encodes the steps a proof walked. An empty list stays a JSON array.
func stepsJSON(steps []string) []byte {
	if len(steps) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(steps)
	return b
}

// RecordVerifyChanges records a run's release proofs, one row per run and
// issue: an issue already recorded keeps the row it made, so a retried
// activity records each proof once (D286). The returned rows follow the input's
// order.
func (s *Store) RecordVerifyChanges(ctx context.Context, in []NewVerifyRunChange) ([]VerifyRunChange, error) {
	out := make([]VerifyRunChange, 0, len(in))
	for _, c := range in {
		switch {
		case c.IssueID == uuid.Nil:
			return nil, errors.New("store: record verify change: missing issue")
		case !c.Status.Valid():
			return nil, fmt.Errorf("store: record verify change: unknown status %q", c.Status)
		}
		row, err := s.q.RecordVerifyRunChange(ctx, db.RecordVerifyRunChangeParams{ID: domain.NewID(),
			VerifyRunID: c.VerifyRunID, ReleaseID: optionalID(c.ReleaseID), IssueID: c.IssueID, Status: string(c.Status),
			Notes: c.Notes, Steps: stepsJSON(c.Steps), EvidenceIds: nonNil(c.EvidenceIDs)})
		if err != nil {
			return nil, mapErr("record verify change", err)
		}
		ch, err := verifyRunChangeFromDB(row)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, nil
}

// ListVerifyChangesForRelease lists a release's proofs, oldest first.
func (s *Store) ListVerifyChangesForRelease(ctx context.Context, releaseID uuid.UUID) ([]VerifyRunChange, error) {
	rows, err := s.q.ListVerifyChangesForRelease(ctx, releaseID)
	if err != nil {
		return nil, mapErr("list verify changes for release", err)
	}
	return verifyRunChangesFromDB(rows)
}

// ListVerifyChangesForIssue lists an issue's proofs, newest first.
func (s *Store) ListVerifyChangesForIssue(ctx context.Context, issueID uuid.UUID) ([]VerifyRunChange, error) {
	rows, err := s.q.ListVerifyChangesForIssue(ctx, issueID)
	if err != nil {
		return nil, mapErr("list verify changes for issue", err)
	}
	return verifyRunChangesFromDB(rows)
}

// ListVerifyChangesForRun lists a Verify run's proofs, oldest first.
func (s *Store) ListVerifyChangesForRun(ctx context.Context, verifyRunID uuid.UUID) ([]VerifyRunChange, error) {
	rows, err := s.q.ListVerifyChangesForRun(ctx, verifyRunID)
	if err != nil {
		return nil, mapErr("list verify changes for run", err)
	}
	return verifyRunChangesFromDB(rows)
}

// ListUnmappedVerifiedChanges lists a project's verified proofs that no
// feature-map update has taken yet (D286).
func (s *Store) ListUnmappedVerifiedChanges(ctx context.Context, projectID uuid.UUID) ([]VerifyRunChange, error) {
	rows, err := s.q.ListUnmappedVerifiedChanges(ctx, projectID)
	if err != nil {
		return nil, mapErr("list unmapped verify changes", err)
	}
	return verifyRunChangesFromDB(rows)
}

// MarkVerifyChangesMapped records that a feature-map issue took these proofs,
// so the next map update does not repeat them (D286). It returns how many rows
// changed.
func (s *Store) MarkVerifyChangesMapped(ctx context.Context, ids []uuid.UUID, issueKey string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	n, err := s.q.MarkVerifyChangesMapped(ctx, db.MarkVerifyChangesMappedParams{MappedInIssue: issueKey, Ids: ids})
	if err != nil {
		return 0, mapErr("mark verify changes mapped", err)
	}
	return n, nil
}

// VerifyCredential is a secret a Verify run's session gets as an environment
// variable (D247). Its secret stays sealed here; handlers must never
// serialize SealedSecret.
type VerifyCredential struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	Target    string
	// Name is the environment variable's name.
	Name         string
	SealedSecret []byte
	SecretHint   string
	CreatedBy    string
	UpdatedBy    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// NewVerifyCredential is the input to CreateVerifyCredential.
type NewVerifyCredential struct {
	ProjectID    uuid.UUID
	Target, Name string
	SealedSecret []byte
	SecretHint   string
	By           string
}

func verifyCredentialFromDB(r db.VerifyCredential) VerifyCredential {
	return VerifyCredential{ID: r.ID, ProjectID: r.ProjectID, Target: r.Target, Name: r.Name, SealedSecret: r.SecretSealed,
		SecretHint: r.SecretHint, CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// CreateVerifyCredential adds a credential. A name the target already has
// fails with ErrConflict.
func (s *Store) CreateVerifyCredential(ctx context.Context, in NewVerifyCredential) (VerifyCredential, error) {
	row, err := s.q.CreateVerifyCredential(ctx, db.CreateVerifyCredentialParams{ID: domain.NewID(), ProjectID: in.ProjectID, Target: in.Target,
		Name: in.Name, SecretSealed: in.SealedSecret, SecretHint: in.SecretHint, By: in.By})
	if err != nil {
		return VerifyCredential{}, mapErr("create verify credential", err)
	}
	return verifyCredentialFromDB(row), nil
}

// GetVerifyCredential loads a credential by id.
func (s *Store) GetVerifyCredential(ctx context.Context, id uuid.UUID) (VerifyCredential, error) {
	row, err := s.q.GetVerifyCredential(ctx, id)
	if err != nil {
		return VerifyCredential{}, mapErr("get verify credential", err)
	}
	return verifyCredentialFromDB(row), nil
}

// ListVerifyCredentials lists a project's credentials by target then name, of
// one target when target is not empty.
func (s *Store) ListVerifyCredentials(ctx context.Context, projectID uuid.UUID, target string) ([]VerifyCredential, error) {
	rows, err := s.q.ListVerifyCredentials(ctx, db.ListVerifyCredentialsParams{ProjectID: projectID, Target: target})
	if err != nil {
		return nil, mapErr("list verify credentials", err)
	}
	out := make([]VerifyCredential, len(rows))
	for i, r := range rows {
		out[i] = verifyCredentialFromDB(r)
	}
	return out, nil
}

// RotateVerifyCredential replaces a credential's secret and its hint.
func (s *Store) RotateVerifyCredential(ctx context.Context, id uuid.UUID, sealed []byte, hint, by string) (VerifyCredential, error) {
	if len(sealed) == 0 {
		return VerifyCredential{}, errors.New("store: rotate verify credential: empty secret")
	}
	row, err := s.q.UpdateVerifyCredentialSecret(ctx, db.UpdateVerifyCredentialSecretParams{ID: id, SecretSealed: sealed, SecretHint: hint, UpdatedBy: by})
	if err != nil {
		return VerifyCredential{}, mapErr("rotate verify credential", err)
	}
	return verifyCredentialFromDB(row), nil
}

// DeleteVerifyCredential removes a credential.
func (s *Store) DeleteVerifyCredential(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteVerifyCredential(ctx, id)
	if err != nil {
		return mapErr("delete verify credential", err)
	}
	if n == 0 {
		return fmt.Errorf("store: delete verify credential: %w", ErrNotFound)
	}
	return nil
}

// VerifyScheduleKind says what a schedule mark is for.
type VerifyScheduleKind string

// The kinds of schedule mark: a target's runs, or the project's
// verify-maintain (whose mark has an empty target).
const (
	VerifyScheduleRun      VerifyScheduleKind = "run"
	VerifyScheduleMaintain VerifyScheduleKind = "maintain"
)

// VerifyScheduleFired returns when the scheduler last fired a target's
// schedule (or, for VerifyScheduleMaintain with an empty target, the project's
// maintenance); the zero time when it never did.
func (s *Store) VerifyScheduleFired(ctx context.Context, projectID uuid.UUID, target string, kind VerifyScheduleKind) (time.Time, error) {
	at, err := s.q.GetVerifySchedule(ctx, db.GetVerifyScheduleParams{ProjectID: projectID, Target: target, Kind: string(kind)})
	if errors.Is(mapErr("get verify schedule", err), ErrNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, mapErr("get verify schedule", err)
	}
	return at, nil
}

// SetVerifyScheduleFired records that the scheduler fired a schedule at the
// given slot.
func (s *Store) SetVerifyScheduleFired(ctx context.Context, projectID uuid.UUID, target string, kind VerifyScheduleKind, at time.Time) error {
	if kind != VerifyScheduleRun && kind != VerifyScheduleMaintain {
		return fmt.Errorf("store: set verify schedule: unknown kind %q", kind)
	}
	if err := s.q.SetVerifySchedule(ctx, db.SetVerifyScheduleParams{ProjectID: projectID, Target: target, Kind: string(kind), LastFiredAt: at}); err != nil {
		return mapErr("set verify schedule", err)
	}
	return nil
}
