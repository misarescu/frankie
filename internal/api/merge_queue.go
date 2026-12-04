package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
)

// The merge queue view (D156): what a repo's queue is doing with each change
// request and what it waits on. The order and the current entry are the queue
// workflow's (invariant 8), read with a query; everything else comes from
// Postgres, and the repo's checks from its provider.

// CommitStatuser reads a commit's checks from its provider; the git provider
// router is one.
type CommitStatuser interface {
	CommitStatus(ctx context.Context, repo, sha string) (domain.CommitStatus, error)
}

// The queue's states for one entry.
const (
	queueWaiting  = "waiting"  // behind the entry being worked on
	queueStarting = "starting" // being worked on, no step recorded yet
	queueUpdating = "updating" // bringing the branch up to date with the base branch
	queueGates    = "gates"    // re-running a command gate on the updated commit
	queueCI       = "ci"       // waiting for the repo's own CI
	queueMerging  = "merging"  // asking the provider to merge
	queueHeld     = "held"     // green, holding the head until the rest of its change set is (D179)
	// In a batch (M16, D206): the entry's gates and CI passed and it waits for
	// the entries before it to merge; it is being synced with the base branch
	// after them (squash); its branch is being put back after its candidate
	// turned red.
	queueGreen     = "green"
	queueSyncing   = "syncing"
	queueResetting = "resetting"
)

// liveChecksTimeout bounds the provider read of a running CI wait's checks.
const liveChecksTimeout = 4 * time.Second

type queueEntryJSON struct {
	Position    int    `json:"position"`
	IssueKey    string `json:"issue_key"`
	IssueTitle  string `json:"issue_title"`
	IssueStatus string `json:"issue_status,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	// ChangeRequestURL is empty when the change request is not recorded.
	ChangeRequestURL    string `json:"change_request_url,omitempty"`
	ChangeRequestNumber int    `json:"change_request_number"`
	Branch              string `json:"branch,omitempty"`
	HeadSHA             string `json:"head_sha,omitempty"`
	// BatchPosition is the entry's place (1-based) among the entries tested
	// together, BatchSize how many there are; zero outside a batch. CandidateSHA
	// is the commit its gates and CI run on, its change on top of the entries
	// before it (M16, D206).
	BatchPosition int    `json:"batch_position,omitempty"`
	BatchSize     int    `json:"batch_size,omitempty"`
	CandidateSHA  string `json:"candidate_sha,omitempty"`
	// State is waiting, starting, updating, gates, ci, green, syncing,
	// resetting, merging or held.
	State string `json:"state"`
	// Step is the queue step the state comes from, e.g. the gate being
	// re-run; empty while waiting.
	Step string `json:"step,omitempty"`
	// StepStatus is that step's status (pending, running, succeeded, ...).
	StepStatus string `json:"step_status,omitempty"`
	// Since is when the entry entered its state: when its step started, or
	// when it joined the queue while waiting.
	Since *time.Time `json:"since,omitempty"`
	// Tries counts the updates made for the entry; more than one means the
	// base branch moved before the merge (D87).
	Tries int `json:"tries,omitempty"`
	// Checks are the repo's CI checks on the commit while the entry waits
	// for them, or as they ended.
	Checks []queueCheckJSON `json:"checks,omitempty"`
	// Repo is the repository whose queue the entry is in.
	Repo string `json:"repo,omitempty"`
	// SetID names the change set the entry belongs to (M15, D179): its change
	// requests merge together, in the project's repository order. SetRepos are the
	// repositories of the set's members in the queues, WaitingFor, for a held
	// entry, those that are not green yet. Revert marks the change request that
	// takes a merged member back out.
	SetID      string   `json:"set_id,omitempty"`
	SetRepos   []string `json:"set_repos,omitempty"`
	WaitingFor []string `json:"waiting_for,omitempty"`
	Revert     bool     `json:"revert,omitempty"`
}

// mergeQueueRepoJSON is one repository's queue of a project.
type mergeQueueRepoJSON struct {
	Repo       string           `json:"repo"`
	BaseBranch string           `json:"base_branch,omitempty"`
	Primary    bool             `json:"primary"`
	Entries    []queueEntryJSON `json:"entries"`
	// FillingUntil is set while the queue waits for more change requests to
	// fill a batch (M16).
	FillingUntil *time.Time `json:"filling_until,omitempty"`
}

type queueCheckJSON struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
}

type mergeQueueJSON struct {
	Repo       string `json:"repo,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	// Source is "workflow" when the queue workflow answered, or "database"
	// when the control plane runs without Temporal and the queue is read
	// from the change requests Postgres records, oldest first.
	Source  string           `json:"source"`
	Entries []queueEntryJSON `json:"entries"`
	// FillingUntil is the primary's, as in the queues.
	FillingUntil *time.Time `json:"filling_until,omitempty"`
	// Queues are the queues of every repository the project links, in its
	// declared order, the primary's included (M15, D179); Entries are the
	// primary's.
	Queues []mergeQueueRepoJSON `json:"queues"`
	// Merged are the change requests the queue merged last, newest first,
	// each with whether a person can revert it (D228).
	Merged []mergedJSON `json:"merged"`
}

// recentMerged is how many merged change requests the queue view lists.
const recentMerged = 8

// mergedJSON is a change request an issue's run merged (D228).
type mergedJSON struct {
	IssueKey    string     `json:"issue_key"`
	IssueTitle  string     `json:"issue_title"`
	IssueStatus string     `json:"issue_status"`
	Repo        string     `json:"repo"`
	Number      int        `json:"number"`
	URL         string     `json:"url"`
	MergeSHA    string     `json:"merge_sha,omitempty"`
	MergedAt    *time.Time `json:"merged_at,omitempty"`
	// Status is merged, or reverted once a revert took it back out.
	Status string `json:"status"`
	// Reverting is set while a person's revert of it is in flight.
	Reverting bool `json:"reverting"`
	// RevertRefusal says why it cannot be reverted from Frankie; empty when it
	// can (by a person who decides change gates).
	RevertRefusal string `json:"revert_refusal,omitempty"`
}

// getMergeQueue returns a project's merge queue:
// GET /api/projects/{project}/merge-queue, the project by its key prefix.
func (s *Server) getMergeQueue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	out := mergeQueueJSON{Source: "workflow", Entries: []queueEntryJSON{}, Queues: []mergeQueueRepoJSON{}}
	repos, err := s.Store.ListProjectRepos(ctx, p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if s.Queries == nil {
		out.Source = "database"
	}
	for _, repo := range repos {
		var view workflow.QueueView
		if s.Queries != nil {
			view, err = workflow.ReadMergeQueue(ctx, s.Queries, repo.FullName)
			if err != nil {
				s.Log.Error("read the merge queue", "repo", repo.FullName, "error", err)
				http.Error(w, "the merge queue could not be read", http.StatusBadGateway)
				return
			}
		} else if view, err = s.queueFromDatabase(ctx, p.ID, repo.FullName); err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		q := mergeQueueRepoJSON{Repo: repo.FullName, BaseBranch: repo.BaseBranch, Primary: repo.Primary, Entries: []queueEntryJSON{}, FillingUntil: fillingUntil(view)}
		for i, e := range queueEntries(view) {
			q.Entries = append(q.Entries, s.queueEntry(ctx, repo.FullName, e, i+1, view))
		}
		if repo.Primary {
			out.Repo, out.BaseBranch, out.Entries, out.FillingUntil = repo.FullName, repo.BaseBranch, q.Entries, q.FillingUntil
		}
		out.Queues = append(out.Queues, q)
	}
	groupChangeSets(out.Queues)
	if out.Merged, err = s.recentMerged(ctx, p.ID); err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, out)
}

// recentMerged lists the project's last merged change requests and whether a
// person can revert each (D228).
func (s *Server) recentMerged(ctx context.Context, projectID uuid.UUID) ([]mergedJSON, error) {
	rows, err := s.Store.ListRecentMergedChangeRequests(ctx, projectID, recentMerged)
	if err != nil {
		return nil, err
	}
	out := make([]mergedJSON, 0, len(rows))
	for _, m := range rows {
		j := mergedJSON{IssueKey: m.IssueKey, IssueTitle: m.IssueTitle, IssueStatus: string(m.IssueStatus), Repo: m.Repo, Number: m.Number,
			URL: m.ProviderRef, MergeSHA: m.MergeSHA, MergedAt: m.MergedAt, Status: m.Status, Reverting: m.Reverting}
		switch {
		case m.Reverting:
			j.RevertRefusal = "a revert of it is under way"
		case m.Status == string(domain.ChangeRequestMerged):
			crs, err := s.Store.ListChangeRequestsForIssue(ctx, m.IssueID)
			if err != nil {
				return nil, err
			}
			if _, err := domain.CheckRevert(domain.Issue{Key: m.IssueKey, Status: m.IssueStatus}, crs, "why"); err != nil {
				j.RevertRefusal = strings.TrimPrefix(err.Error(), domain.ErrCannotRevert.Error()+" "+m.IssueKey+": ")
			}
		}
		out = append(out, j)
	}
	return out, nil
}

// groupChangeSets says, for each entry of a change set, which repositories hold
// the set's other members and, for a held one, which of them it waits for: the
// ones whose members are not green yet (D179). The set's members are read from
// the queues, in the project's repository order.
func groupChangeSets(queues []mergeQueueRepoJSON) {
	members := map[string][]string{} // set ID -> repositories of its members, in order
	held := map[string]map[string]bool{}
	for _, q := range queues {
		for _, e := range q.Entries {
			if e.SetID == "" || e.Revert {
				continue
			}
			members[e.SetID] = append(members[e.SetID], q.Repo)
			if held[e.SetID] == nil {
				held[e.SetID] = map[string]bool{}
			}
			held[e.SetID][q.Repo] = e.State == queueHeld
		}
	}
	for qi := range queues {
		for ei := range queues[qi].Entries {
			e := &queues[qi].Entries[ei]
			if e.SetID == "" || e.Revert {
				continue
			}
			e.SetRepos = members[e.SetID]
			if e.State != queueHeld {
				continue
			}
			for _, repo := range members[e.SetID] {
				if repo != e.Repo && !held[e.SetID][repo] {
					e.WaitingFor = append(e.WaitingFor, repo)
				}
			}
		}
	}
}

// queueEntries lists the entries in merge order: the batch (whose first entry
// is Current) when there is one, else Current, then the pending ones. An entry
// is listed once.
func queueEntries(v workflow.QueueView) []workflow.QueueViewEntry {
	if len(v.Batch) < 2 {
		return v.Entries()
	}
	return append(slices.Clone(v.Batch), v.Pending...)
}

// fillingUntil is the end of the queue's batch wait, nil when it does not wait.
func fillingUntil(v workflow.QueueView) *time.Time {
	if v.FillingUntil.IsZero() {
		return nil
	}
	t := v.FillingUntil
	return &t
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// projectByPrefix finds a project by its issue key prefix.
func (s *Server) projectByPrefix(ctx context.Context, prefix string) (domain.Project, bool, error) {
	projects, err := s.Store.ListProjects(ctx)
	if err != nil {
		return domain.Project{}, false, err
	}
	for _, p := range projects {
		if p.KeyPrefix == prefix {
			return p, true, nil
		}
	}
	return domain.Project{}, false, nil
}

// queueFromDatabase reads the queue without Temporal: the queued issues of the
// projects that link the repository, with an open change request, oldest first,
// the first being the one whose queue steps ran last. The workflow's order is the order they arrived
// in, which is the same (D87).
func (s *Server) queueFromDatabase(ctx context.Context, projectID uuid.UUID, repo string) (workflow.QueueView, error) {
	// The repository's queue is one, whichever project its issues are in (D190).
	ids := []uuid.UUID{projectID}
	linking, err := s.Store.ProjectsForRepo(ctx, repo)
	if err != nil {
		return workflow.QueueView{}, err
	}
	for _, p := range linking {
		if p.ID != projectID {
			ids = append(ids, p.ID)
		}
	}
	var issues []store.IssueSummary
	for _, id := range ids {
		in, err := s.Store.ListProjectIssues(ctx, id)
		if err != nil {
			return workflow.QueueView{}, err
		}
		issues = append(issues, in...)
	}
	type queued struct {
		entry workflow.QueueViewEntry
		at    time.Time
	}
	var all []queued
	for _, is := range issues {
		if is.Status != domain.IssueQueued {
			continue
		}
		crs, err := s.Store.ListChangeRequestsForIssue(ctx, is.ID)
		if err != nil {
			return workflow.QueueView{}, err
		}
		for _, cr := range crs {
			if cr.Status != string(domain.ChangeRequestOpen) || cr.Repo != repo {
				continue
			}
			all = append(all, queued{at: cr.CreatedAt, entry: workflow.QueueViewEntry{
				IssueKey: is.Key, RunID: cr.RunID.String(), Number: cr.Number, Branch: cr.Branch, HeadSHA: cr.HeadSHA,
				StepID: s.enqueueStepID(ctx, cr.RunID),
			}})
		}
	}
	slices.SortStableFunc(all, func(a, b queued) int { return a.at.Compare(b.at) })
	view := workflow.QueueView{Repo: repo}
	for i, q := range all {
		if i == 0 {
			e := q.entry
			view.Current = &e
			continue
		}
		view.Pending = append(view.Pending, q.entry)
	}
	return view, nil
}

// enqueueStepID is the ID of the step that enqueued the run's change
// request, read from the queue's own steps, which are recorded under it.
func (s *Server) enqueueStepID(ctx context.Context, runID uuid.UUID) string {
	steps, err := s.Store.ListStepRuns(ctx, runID)
	if err != nil {
		return ""
	}
	for i := len(steps) - 1; i >= 0; i-- {
		if id, ok := strings.CutSuffix(steps[i].StepID, queueUpdateSuffix); ok {
			return id
		}
	}
	return ""
}

// The queue's step IDs are the enqueue step's plus these (workflow.MergeQueue).
const (
	queueUpdateSuffix = "-update"
	queueCISuffix     = "-ci"
	queueMergeSuffix  = "-merge"
	queueSyncSuffix   = "-sync"
	queueResetSuffix  = "-reset"
	queueSyncCISuffix = "-sync-ci"
)

// queueEntry joins one queue entry with its issue, change request and step
// runs. A part that cannot be read leaves its fields out: the entry still
// shows.
func (s *Server) queueEntry(ctx context.Context, repo string, e workflow.QueueViewEntry, position int, view workflow.QueueView) queueEntryJSON {
	batch := 0
	if len(view.Batch) > 1 {
		batch = len(view.Batch)
	}
	out := s.queueEntryState(ctx, repo, e, position, view.Current != nil, batch)
	if position <= batch {
		out.BatchPosition, out.BatchSize, out.CandidateSHA = position, batch, e.Candidate
	}
	out.Repo, out.SetID, out.Revert = repo, e.SetID, e.Revert
	if e.Held {
		out.State = queueHeld
	}
	return out
}

// queueEntryState is queueEntry before what a change set adds.
func (s *Server) queueEntryState(ctx context.Context, repo string, e workflow.QueueViewEntry, position int, working bool, batch int) queueEntryJSON {
	active := working && (position == 1 || position <= batch)
	out := queueEntryJSON{Position: position, IssueKey: e.IssueKey, ChangeRequestNumber: e.Number, Branch: e.Branch, HeadSHA: e.HeadSHA,
		RunID: e.RunID, State: queueWaiting}
	if active {
		out.State = queueStarting
	}
	var issueID uuid.UUID
	if is, err := s.Store.GetIssueByKey(ctx, e.IssueKey); err == nil {
		out.IssueTitle, out.IssueStatus, issueID = is.Title, string(is.Status), is.ID
	}
	var joined time.Time
	if issueID != uuid.Nil {
		if crs, err := s.Store.ListChangeRequestsForIssue(ctx, issueID); err == nil {
			for _, cr := range crs {
				if cr.Number == e.Number && cr.Repo == repo {
					out.ChangeRequestURL, joined = cr.ProviderRef, cr.CreatedAt
				}
			}
		}
	}
	runID, err := uuid.Parse(e.RunID)
	if err != nil {
		return out
	}
	steps, err := s.Store.ListStepRuns(ctx, runID)
	if err != nil {
		return out
	}
	var enqueued time.Time
	for _, st := range steps {
		if e.StepID != "" && st.StepID == e.StepID && st.Attempt == e.Attempt {
			enqueued = firstTime(st.StartedAt, st.CreatedAt) // the enqueue step: when it joined
			joined = enqueued
		}
	}
	var latest *domain.StepRun
	for i := range steps {
		st := steps[i]
		if e.StepID == "" || !isQueueStep(st, e.StepID) {
			continue
		}
		// A step recorded before the entry joined is the run's own, such as the
		// merge approval (`<enqueue>-approval`, D92), not one the queue ran.
		if st.CreatedAt.Before(enqueued) {
			continue
		}
		// A batched entry's steps of an earlier pass are history.
		if e.BatchSize > 1 && st.Attempt != batchStepAttempt(e) {
			continue
		}
		if strings.HasSuffix(st.StepID, queueUpdateSuffix) {
			out.Tries++
		}
		if latest == nil || st.CreatedAt.After(latest.CreatedAt) || (st.CreatedAt.Equal(latest.CreatedAt) && st.Attempt > latest.Attempt) {
			latest = &steps[i]
		}
	}
	if latest == nil || !active {
		if !joined.IsZero() {
			out.Since = &joined
		}
		return out
	}
	since := firstTime(latest.StartedAt, latest.CreatedAt)
	out.Since, out.Step, out.StepStatus = &since, strings.TrimPrefix(latest.StepID, e.StepID+"-"), string(latest.Status)
	switch {
	case strings.HasSuffix(latest.StepID, queueUpdateSuffix):
		out.State = queueUpdating
	case strings.HasSuffix(latest.StepID, queueSyncSuffix):
		out.State = queueSyncing
	case strings.HasSuffix(latest.StepID, queueResetSuffix):
		out.State = queueResetting
	case strings.HasSuffix(latest.StepID, queueCISuffix):
		out.State = queueCI
		out.Checks = s.queueChecks(ctx, repo, e, *latest)
		// Its candidate is green and it waits for the entries before it to merge.
		if position > 1 && position <= batch && latest.Status == domain.ExecSucceeded && !strings.HasSuffix(latest.StepID, queueSyncCISuffix) {
			out.State = queueGreen
		}
	case strings.HasSuffix(latest.StepID, queueMergeSuffix):
		out.State = queueMerging
	default:
		out.State = queueGates
	}
	return out
}

// batchStepAttempt is the attempt the queue records a batched entry's steps
// under in its current pass (workflow's batchAttempt).
func batchStepAttempt(e workflow.QueueViewEntry) int {
	const maxBatchPasses = 10
	return (max(e.Attempt, 1)-1)*maxBatchPasses + min(e.Passes, maxBatchPasses-1) + 1
}

// isQueueStep reports whether a step run is one the queue recorded for the
// entry whose enqueue step is enqueueID: its update, CI wait, merge, or a
// command gate it re-ran.
func isQueueStep(st domain.StepRun, enqueueID string) bool {
	rest, ok := strings.CutPrefix(st.StepID, enqueueID+"-")
	return ok && rest != "" && (st.Kind == domain.StepGate || st.Kind == domain.StepAction)
}

// firstTime is the first time given, else the second.
func firstTime(a *time.Time, b time.Time) time.Time {
	if a != nil {
		return *a
	}
	return b
}

// queueChecks are the checks of the repo's CI on the entry's commit: read
// from the provider while the wait runs, from the recorded result once it
// ended.
func (s *Server) queueChecks(ctx context.Context, repo string, e workflow.QueueViewEntry, ci domain.StepRun) []queueCheckJSON {
	var checks []domain.Check
	if ci.Status.Terminal() {
		results, err := s.Store.ListGateResultsForRun(ctx, ci.RunID)
		if err != nil {
			return nil
		}
		for _, r := range results {
			var d domain.ProviderChecksDetails
			if r.StepRunID == ci.ID && r.Type == domain.GateProviderChecks && json.Unmarshal(r.Details, &d) == nil {
				checks = d.Checks
			}
		}
	} else if s.Checks != nil {
		sha := cmp.Or(ci.CommitSHA, e.Candidate, e.HeadSHA)
		cctx, cancel := context.WithTimeout(ctx, liveChecksTimeout)
		defer cancel()
		st, err := s.Checks.CommitStatus(cctx, repo, sha)
		if err != nil {
			s.Log.Warn("read the checks of a queued change request", "issue", e.IssueKey, "error", err)
			return nil
		}
		checks = st.Checks
	}
	out := make([]queueCheckJSON, 0, len(checks))
	for _, c := range checks {
		out = append(out, queueCheckJSON{Name: c.Name, State: string(c.State), URL: c.URL})
	}
	return out
}
