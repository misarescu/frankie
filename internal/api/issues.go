package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// issueSummaryJSON is an issue as the board lists it (D59). Parent and
// dependencies are keys of issues in the same project, so a client can draw
// the hierarchy and the dependency graph from one list.
type issueSummaryJSON struct {
	Key       string   `json:"key"`
	Number    int      `json:"number"`
	Type      string   `json:"type"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Priority  int      `json:"priority"`
	Parent    string   `json:"parent,omitempty"`
	DependsOn []string `json:"depends_on"`
	Labels    []string `json:"labels"`
	SourceRef string   `json:"source_ref,omitempty"`
	// Repository is the repository the issue's change is made in, when its text
	// names one (D189); empty is the project's primary.
	Repository string      `json:"repository,omitempty"`
	CostUSD    float64     `json:"cost_usd"`
	LatestRun  *runRefJSON `json:"latest_run,omitempty"`
	// ChangeRequest is the issue's newest change request (M5.1).
	ChangeRequest *crRefJSON `json:"change_request,omitempty"`
	// StartRequestedAt is set once someone asked to start the issue itself (D62).
	StartRequestedAt *time.Time `json:"start_requested_at,omitempty"`
	// TotalCostUSD is CostUSD plus what every issue under it spent (D142).
	TotalCostUSD float64 `json:"total_cost_usd"`
	// HasSpec says the issue has text beyond its title; the backlog shows a
	// draft's spec as written or not (D227).
	HasSpec   bool      `json:"has_spec"`
	CreatedAt time.Time `json:"created_at"`
	// StoppedAt is set while a person's stop holds the issue back (D226).
	StoppedAt *time.Time `json:"stopped_at,omitempty"`
}

type crRefJSON struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Status string `json:"status"`
	// Count is how many change requests the latest one's run opened; more than
	// one for an issue across several repositories (M15, D175).
	Count int `json:"count,omitempty"`
}

type runRefJSON struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status"`
}

// listIssues lists one project's issues, highest priority first: GET /api/issues?project=<name>.
func (s *Server) listIssues(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("project")
	if name == "" {
		http.Error(w, "project is required, e.g. ?project=misarescu/frankie", http.StatusBadRequest)
		return
	}
	p, err := s.Store.GetProjectByName(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	issues, err := s.Store.ListProjectIssues(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	deps, err := s.Store.ProjectDependencies(r.Context(), p.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	byID := make(map[uuid.UUID]store.IssueSummary, len(issues))
	for _, is := range issues {
		byID[is.ID] = is
	}
	dependsOn := make(map[uuid.UUID][]store.IssueSummary)
	for _, d := range deps {
		dependsOn[d.IssueID] = append(dependsOn[d.IssueID], byID[d.DependsOnID])
	}
	repoNames := map[uuid.UUID]string{}
	out := make([]issueSummaryJSON, len(issues))
	for i, is := range issues {
		js := issueSummaryJSON{Key: is.Key, Number: is.Number, Type: string(is.Type), Title: is.Title, Status: string(is.Status),
			Priority: is.Priority, DependsOn: []string{}, Labels: nonNilStrings(is.Labels),
			SourceRef: is.SourceRef, CostUSD: is.CostUSD, StartRequestedAt: is.StartRequestedAt, TotalCostUSD: is.TotalCostUSD,
			HasSpec: strings.TrimSpace(is.Spec) != "", CreatedAt: is.CreatedAt, StoppedAt: is.StoppedAt}
		if js.Repository, err = s.repositoryName(r.Context(), repoNames, is.RepositoryID); err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		deps := dependsOn[is.ID]
		slices.SortFunc(deps, func(a, b store.IssueSummary) int { return a.Number - b.Number })
		for _, d := range deps {
			js.DependsOn = append(js.DependsOn, d.Key)
		}
		if is.ParentID != nil {
			js.Parent = byID[*is.ParentID].Key
		}
		if is.LatestRunID != uuid.Nil {
			js.LatestRun = &runRefJSON{ID: is.LatestRunID, Status: string(is.LatestRunStatus)}
		}
		if cr := is.LatestChangeRequest; cr.Number > 0 {
			js.ChangeRequest = &crRefJSON{Number: cr.Number, URL: cr.URL, Status: cr.Status, Count: cr.RunCount}
		}
		out[i] = js
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// issueRefJSON names a related issue on the issue page.
type issueRefJSON struct {
	Key    string `json:"key"`
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Mode is how the issue waits for this one when it is not a plain blocker
	// (D198): "together" or "released". Only on an issue's depends_on.
	Mode string `json:"mode,omitempty"`
}

type issueRunJSON struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status"`
	// Workflow is what the run executes, as name@version: the project's
	// workflow, or "refine@1" for a refinement (D66).
	Workflow   string     `json:"workflow"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	CostUSD    float64    `json:"cost_usd"`
}

type liveRunJSON struct {
	ID         uuid.UUID `json:"id"`
	Status     string    `json:"status"`
	Workflow   string    `json:"workflow"`
	CreatedAt  time.Time `json:"created_at"`
	IssueKey   string    `json:"issue_key"`
	IssueTitle string    `json:"issue_title"`
}

type usageJSON struct {
	CostUSD      float64 `json:"cost_usd"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
}

type changeRequestJSON struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	URL     string `json:"url"`
	Branch  string `json:"branch"`
	HeadSHA string `json:"head_sha"`
	Status  string `json:"status"`
}

// proposedByJSON is where an agent-proposed issue came from (D177): the run and
// step that opened it, and the issue the run works on.
type proposedByJSON struct {
	RunID     string `json:"run_id"`
	StepRunID string `json:"step_run_id"`
	StepID    string `json:"step_id"`
	IssueKey  string `json:"issue_key,omitempty"`
}

// issueDetailJSON is the issue page (D59).
type issueDetailJSON struct {
	Key                string     `json:"key"`
	Number             int        `json:"number"`
	Project            string     `json:"project"`
	Type               string     `json:"type"`
	Title              string     `json:"title"`
	Status             string     `json:"status"`
	Priority           int        `json:"priority"`
	Spec               string     `json:"spec"`
	AcceptanceCriteria []string   `json:"acceptance_criteria"`
	Labels             []string   `json:"labels"`
	SourceRef          string     `json:"source_ref,omitempty"`
	CreatedBy          string     `json:"created_by"`
	StartRequestedAt   *time.Time `json:"start_requested_at,omitempty"`
	StartRequestedBy   string     `json:"start_requested_by,omitempty"`
	// StartRequestedVia is the ancestor whose start request covers the issue,
	// when it has none of its own; StartRequestedBy is then that request's (D62).
	StartRequestedVia string              `json:"start_requested_via,omitempty"`
	SpecApprovedAt    *time.Time          `json:"spec_approved_at,omitempty"`
	SpecApprovedBy    string              `json:"spec_approved_by,omitempty"`
	SpecFeedback      string              `json:"spec_feedback,omitempty"`
	SpecProposal      *domain.RefinedSpec `json:"spec_proposal,omitempty"`
	// SpecRejectedAt is set while a draft is held (D64, D66): its spec was sent
	// back or its refinement failed, and it waits until someone asks again.
	SpecRejectedAt *time.Time `json:"spec_rejected_at,omitempty"`
	// SourceUpdatedAt is the provider issue's updated_at the spec was read at;
	// an edit of a draft carries it back as base_updated_at (D153).
	SourceUpdatedAt *time.Time `json:"source_updated_at,omitempty"`
	// ProposedBy is the run and step of the agent that opened the issue with
	// the open-issue tool, when one did (D177).
	ProposedBy *proposedByJSON `json:"proposed_by,omitempty"`
	// SpecEdit says whether and how the spec can be edited now; SpecEdits lists
	// the edits made in the page, oldest first (D153).
	SpecEdit  specEditJSON      `json:"spec_edit"`
	SpecEdits []specEditLogJSON `json:"spec_edits"`
	// Who completed or canceled the issue, when, and why (D70).
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
	ClosedBy    string     `json:"closed_by,omitempty"`
	CloseReason string     `json:"close_reason,omitempty"`
	// StoppedAt and StoppedBy: a person stopped the issue's run (D226) and it
	// waits until someone starts it again.
	StoppedAt  *time.Time     `json:"stopped_at,omitempty"`
	StoppedBy  string         `json:"stopped_by,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	Parent     *issueRefJSON  `json:"parent,omitempty"`
	Children   []issueRefJSON `json:"children"`
	DependsOn  []issueRefJSON `json:"depends_on"`
	Dependents []issueRefJSON `json:"dependents"`
	Runs       []issueRunJSON `json:"runs"`
	// LiveRuns are the active runs of the issue and of every issue under it,
	// oldest first, for the issue page's live view (M5.1).
	LiveRuns       []liveRunJSON       `json:"live_runs"`
	Usage          usageJSON           `json:"usage"`
	ChangeRequests []changeRequestJSON `json:"change_requests"`
	// Previews are the preview environments of the issue's change requests,
	// the ones that exist first (M20.1, D264).
	Previews []previewJSON `json:"previews"`
	// FileHints and ChangedPaths are what overlap warnings compare (D63);
	// Overlaps lists the in-flight issues of the project this one likely collides with.
	FileHints    []string      `json:"file_hints"`
	ChangedPaths []string      `json:"changed_paths"`
	Overlaps     []overlapJSON `json:"overlaps"`
	// TotalCostUSD is usage.cost_usd plus what every issue under it spent (D142).
	TotalCostUSD float64 `json:"total_cost_usd"`
	// Flag is the feature flag the issue's change ships behind (D159).
	Flag string `json:"flag,omitempty"`
	// Repository is the repository the issue's change is made in, when its text
	// names one (D189); empty is the project's primary.
	Repository string `json:"repository,omitempty"`
	// Plan is the planner's breakdown of an epic while it waits for a person,
	// is being written or was sent back; Planning is true while the planner
	// runs (D178).
	Plan     *planJSON `json:"plan,omitempty"`
	Planning bool      `json:"planning,omitempty"`
	// Triage is which workflow the issue runs and why, once triage looked at
	// it (D220, D270); absent before, and in a project without triage.
	Triage *domain.TriageDecision `json:"triage,omitempty"`
	// Proof is the newest Verify proof of the issue, with the release version it
	// was proved in (D286); null until a release's Verify run proves it.
	Proof *proofJSON `json:"proof"`
}

// getIssue returns one issue with its relations, runs and usage: GET /api/issues/{key}.
func (s *Server) getIssue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	is, err := s.Store.GetIssueByKey(ctx, r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such issue", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out, err := s.issueDetail(ctx, is)
	if err != nil {
		s.Log.Warn("issue detail", "issue", is.Key, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) issueDetail(ctx context.Context, is domain.Issue) (issueDetailJSON, error) {
	out := issueDetailJSON{Key: is.Key, Number: is.Number, Type: string(is.Type), Title: is.Title, Status: string(is.Status),
		Priority: is.Priority, Spec: is.Spec, AcceptanceCriteria: nonNilStrings(is.AcceptanceCriteria), Labels: nonNilStrings(is.Labels),
		SourceRef: is.SourceRef, Flag: is.FlagName, CreatedBy: is.CreatedBy, CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt,
		StartRequestedAt: is.StartRequestedAt, StartRequestedBy: is.StartRequestedBy,
		SpecApprovedAt: is.SpecApprovedAt, SpecApprovedBy: is.SpecApprovedBy, SpecFeedback: is.SpecFeedback,
		SpecRejectedAt: is.SpecRejectedAt, SpecProposal: is.SpecProposal, Plan: planOf(is.PlanProposal), ClosedAt: is.ClosedAt, ClosedBy: is.ClosedBy, CloseReason: is.CloseReason,
		StoppedAt: is.StoppedAt, StoppedBy: is.StoppedBy, Triage: is.Triage}
	p, err := s.Store.GetProject(ctx, is.ProjectID)
	if err != nil {
		return out, err
	}
	out.Project = p.Name
	if out.Repository, err = s.repositoryName(ctx, nil, is.RepositoryID); err != nil {
		return out, err
	}
	out.SourceUpdatedAt = is.SourceUpdatedAt
	if o, ok, err := s.Store.GetAgentIssueOrigin(ctx, is.ID); err != nil {
		return out, err
	} else if ok {
		out.ProposedBy = &proposedByJSON{RunID: o.RunID.String(), StepRunID: o.StepRunID.String(), StepID: o.StepID, IssueKey: o.SourceIssueKey}
	}
	active, err := s.Store.CountActiveRuns(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.SpecEdit = s.specEditState(ctx, is, active)
	edits, err := s.Store.ListSpecEdits(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.SpecEdits = make([]specEditLogJSON, len(edits))
	for i, e := range edits {
		out.SpecEdits[i] = specEditLogJSON{At: e.CreatedAt, By: e.EditedBy, Kind: string(e.Kind), Note: e.Note}
	}
	if out.StartRequestedBy == "" {
		by, via, err := s.Store.StartRequester(ctx, is)
		if err != nil {
			return out, err
		}
		if by != "" {
			out.StartRequestedBy, out.StartRequestedVia = by, via
		}
	}
	if is.ParentID != nil {
		parent, err := s.Store.GetIssue(ctx, *is.ParentID)
		if err != nil {
			return out, err
		}
		ref := issueRef(parent)
		out.Parent = &ref
	}
	for _, rel := range []struct {
		list func() ([]domain.Issue, error)
		into *[]issueRefJSON
	}{
		{func() ([]domain.Issue, error) { return s.Store.ListIssueChildren(ctx, is.ID) }, &out.Children},
		{func() ([]domain.Issue, error) { return s.Store.ListIssueDependents(ctx, is.ID) }, &out.Dependents},
	} {
		issues, err := rel.list()
		if err != nil {
			return out, err
		}
		*rel.into = make([]issueRefJSON, len(issues))
		for i, x := range issues {
			(*rel.into)[i] = issueRef(x)
		}
	}
	deps, err := s.Store.ListIssueDependencies(ctx, is.ID)
	if err != nil {
		return out, err
	}
	modes, err := s.Store.ListIssueDependencyModes(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.DependsOn = make([]issueRefJSON, len(deps))
	for i, d := range deps {
		out.DependsOn[i] = issueRef(d)
		if m := modes[d.ID]; m != domain.DependencyBlocks {
			out.DependsOn[i].Mode = string(m)
		}
	}
	runs, err := s.Store.ListIssueRuns(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.Runs = make([]issueRunJSON, len(runs))
	for i, run := range runs {
		out.Runs[i] = issueRunJSON{ID: run.ID, Status: string(run.Status), Workflow: run.WorkflowVersion, CreatedAt: run.CreatedAt,
			StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, CostUSD: run.CostUSD}
		if strings.HasPrefix(run.WorkflowVersion, "plan@") && (run.Status == domain.ExecRunning || run.Status == domain.ExecPending) {
			out.Planning = true
		}
	}
	live, err := s.Store.ListActiveRunsUnder(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.LiveRuns = make([]liveRunJSON, len(live))
	for i, run := range live {
		out.LiveRuns[i] = liveRunJSON{ID: run.ID, Status: string(run.Status), Workflow: run.WorkflowVersion, CreatedAt: run.CreatedAt,
			IssueKey: run.IssueKey, IssueTitle: run.IssueTitle}
	}
	u, err := s.Store.IssueUsage(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.Usage = usageJSON{CostUSD: u.CostUSD, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens}
	if out.TotalCostUSD, err = s.Store.IssueTotalCost(ctx, is.ID); err != nil {
		return out, err
	}
	crs, err := s.Store.ListChangeRequestsForIssue(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.FileHints, out.ChangedPaths = nonNilStrings(is.FileHints), nonNilStrings(is.ChangedPaths)
	if out.Overlaps, err = s.overlaps(ctx, map[string]bool{is.Key: true}); err != nil {
		return out, err
	}
	out.ChangeRequests = make([]changeRequestJSON, len(crs))
	for i, cr := range crs {
		out.ChangeRequests[i] = changeRequestJSON{Repo: cr.Repo, Number: cr.Number, URL: cr.ProviderRef,
			Branch: cr.Branch, HeadSHA: cr.HeadSHA, Status: cr.Status}
	}
	pvs, err := s.Store.PreviewsForIssue(ctx, is.ID)
	if err != nil {
		return out, err
	}
	out.Previews = s.previewItems(ctx, pvs)
	changes, err := s.Store.ListVerifyChangesForIssue(ctx, is.ID)
	if err != nil {
		return out, err
	}
	if len(changes) > 0 {
		if out.Proof, err = s.issueProof(ctx, changes[0]); err != nil {
			return out, err
		}
	}
	return out, nil
}

func issueRef(is domain.Issue) issueRefJSON {
	return issueRefJSON{Key: is.Key, Type: string(is.Type), Title: is.Title, Status: string(is.Status)}
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// repositoryName is the full name of the repository an issue's change is made in
// (D189), "" for none, looked up the same way for the list and the page. cache,
// when given, holds what the list already read.
func (s *Server) repositoryName(ctx context.Context, cache map[uuid.UUID]string, id *uuid.UUID) (string, error) {
	if id == nil {
		return "", nil
	}
	if name, ok := cache[*id]; ok {
		return name, nil
	}
	repo, err := s.Store.GetRepository(ctx, *id)
	if err != nil {
		return "", err
	}
	if cache != nil {
		cache[*id] = repo.FullName
	}
	return repo.FullName, nil
}
