package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// PlanStarter starts the planner on an epic (D178); the control plane's
// Temporal client satisfies it.
type PlanStarter interface {
	StartPlan(ctx context.Context, in activities.IssueRunInput) error
}

// planWriter writes an approved plan's issues (D178); *issuewrite.Writer
// satisfies it.
type planWriter interface {
	WritePlan(ctx context.Context, issues issuewrite.IssueReader, epic domain.Issue, p domain.PlanProposal, by string) ([]string, error)
}

// maxPlanWrite bounds one approval's writes to the git host; ApprovalLease
// outlasts it, so a retry never overlaps a live approval.
const maxPlanWrite = 4 * time.Minute

// planJSON is an epic's plan proposal as the inbox and the issue page show it.
type planJSON struct {
	// Kind is "split" for the split of a story across repositories (D198),
	// else "breakdown".
	Kind string `json:"kind"`
	// State is proposed, approving or rejected.
	State   string            `json:"state"`
	Summary string            `json:"summary,omitempty"`
	Items   []domain.PlanItem `json:"items"`
	// Edges order a split's sub-issues, each together or released (D198).
	Edges []domain.PlanEdge `json:"edges"`
	// RunID is the planning run, for its transcript.
	RunID    string `json:"run_id,omitempty"`
	EditedBy string `json:"edited_by,omitempty"`
	// Feedback is why a rejected proposal was sent back.
	Feedback string `json:"feedback,omitempty"`
	// WriteError is why the last approval stopped; Written are the items it
	// had written by then, which cannot change.
	WriteError string            `json:"write_error,omitempty"`
	Written    []planWrittenJSON `json:"written"`
	ApprovedBy string            `json:"approved_by,omitempty"`
}

type planWrittenJSON struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

func planOf(p *domain.PlanProposal) *planJSON {
	if p == nil {
		return nil
	}
	out := &planJSON{Kind: "breakdown", State: string(p.State), Summary: p.Summary, Items: p.Items, Edges: p.Edges, RunID: p.RunID, EditedBy: p.EditedBy, Feedback: p.Feedback,
		WriteError: p.WriteError, ApprovedBy: p.ApprovedBy, Written: make([]planWrittenJSON, len(p.Written))}
	for i, w := range p.Written {
		out.Written[i] = planWrittenJSON{ID: w.ID, Key: w.Key}
	}
	if p.Kind == domain.PlanSplit {
		out.Kind = "split"
	}
	if out.Items == nil {
		out.Items = []domain.PlanItem{}
	}
	if out.Edges == nil {
		out.Edges = []domain.PlanEdge{}
	}
	return out
}

// planInboxJSON is a plan waiting in the approvals inbox: the epic it plans and
// its proposal.
type planInboxJSON struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Project   string   `json:"project"`
	SourceRef string   `json:"source_ref,omitempty"`
	Labels    []string `json:"labels"`
	// Flags is whether the project ships changes behind feature flags (D159),
	// so the editor offers a flag per item.
	Flags bool `json:"flags"`
	// Repositories are the repositories the project links, which a split's
	// sub-issues are made in (D198).
	Repositories []string `json:"repositories"`
	RequestedBy  string   `json:"requested_by,omitempty"`
	planJSON
}

// listPlans lists the plans waiting for a person: GET /api/plans.
func (s *Server) listPlans(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	epics, err := s.Store.ListPlanProposals(ctx)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	visibleAll, visible, err := s.visibleProjects(ctx)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	projects := map[string]domain.Project{}
	out := make([]planInboxJSON, 0, len(epics))
	for _, e := range epics {
		if !sees(visibleAll, visible, e.ProjectID) {
			continue
		}
		p, ok := projects[e.ProjectID.String()]
		if !ok {
			if p, err = s.Store.GetProject(ctx, e.ProjectID); err != nil {
				http.Error(w, "store error", http.StatusInternalServerError)
				return
			}
			projects[e.ProjectID.String()] = p
		}
		linked, err := s.Store.LinkedRepoNames(ctx, e.ProjectID)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		out = append(out, planInboxJSON{Key: e.Key, Title: e.Title, Project: p.Name, SourceRef: e.SourceRef, Labels: nonNilStrings(e.Labels),
			Flags: p.FlagsEnabled, Repositories: nonNilStrings(linked), planJSON: *planOf(e.PlanProposal)})
	}
	writeJSONStatus(w, http.StatusOK, out)
}

// planningNow says whether a planning run of the epic is active.
func (s *Server) planningNow(ctx context.Context, epic domain.Issue) (bool, error) {
	runs, err := s.Store.ListIssueRuns(ctx, epic.ID)
	if err != nil {
		return false, err
	}
	for _, r := range runs {
		if strings.HasPrefix(r.WorkflowVersion, "plan@") && (r.Status == domain.ExecRunning || r.Status == domain.ExecPending) {
			return true, nil
		}
	}
	return false, nil
}

// relationsOK says whether a git host keeps a parent and blockers on an issue,
// which a plan is made of (D174); an unknown host is given the benefit of the
// doubt.
func relationsOK(k domain.GitProviderKind) bool {
	return k == "" || k == domain.GitProviderGitHub
}

const noRelationsMessage = "this project's git host cannot keep a parent or blockers on an issue, which a plan is made of; write the issues one by one"

// beginPlan starts the planner on an epic, passing it the epic's existing
// issues and, for a plan that was sent back, the feedback and the proposal it
// replaces (D178).
func (s *Server) beginPlan(ctx context.Context, epic domain.Issue, repo store.ActiveProjectRepo, prev *domain.PlanProposal, split bool) error {
	in := activities.IssueRunInput{
		IssueID: epic.ID.String(), IssueKey: epic.Key, Title: epic.Title, Spec: epic.Spec, AcceptanceCriteria: epic.AcceptanceCriteria,
		SourceURL: epic.SourceRef, Repo: repo.FullName, BaseBranch: repo.BaseBranch, Labels: epic.Labels, Type: string(epic.Type),
	}
	children, err := s.Store.ListIssueChildren(ctx, epic.ID)
	if err != nil {
		return err
	}
	for _, c := range children {
		if c.Status != domain.IssueCanceled {
			in.Children = append(in.Children, activities.ExistingIssue{Key: c.Key, Type: string(c.Type), Title: c.Title, Status: string(c.Status)})
		}
	}
	if split {
		// The issue is split across the project's repositories, the primary,
		// which the planner has checked out, first (D198).
		linked, err := s.Store.LinkedRepoNames(ctx, epic.ProjectID)
		if err != nil {
			return err
		}
		in.SplitRepos = append([]string{repo.FullName}, slices.DeleteFunc(linked, func(n string) bool { return strings.EqualFold(n, repo.FullName) })...)
	}
	if prev != nil && prev.State == domain.PlanRejected {
		in.PlanFeedback = prev.Feedback
		if raw, err := json.Marshal(domain.IssueBreakdown{Summary: prev.Summary, Items: prev.Items, Edges: prev.Edges}); err == nil {
			in.PlanPrevious = string(raw)
		}
	}
	return s.Planner.StartPlan(ctx, in)
}

// startPlan asks the planner to break an issue down into sub-issues, whatever
// its type label unless it is a bug (D214):
// POST /api/issues/{key}/plan. The proposal waits in the approvals inbox; a
// plan that was sent back runs again with its feedback (D178).
func (s *Server) startPlan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	epic, err := s.Store.GetIssueByKey(ctx, r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such issue", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	switch {
	case epic.Type == domain.IssueBug:
		http.Error(w, "a bug is not planned", http.StatusUnprocessableEntity)
		return
	case epic.PlanProposal != nil && epic.PlanProposal.State == domain.PlanRejected && epic.PlanProposal.Kind == domain.PlanSplit:
		http.Error(w, "a split of the issue was sent back; split it again instead", http.StatusConflict)
		return
	case epic.Status == domain.IssueMerged || epic.Status == domain.IssueReleased || epic.Status == domain.IssueDone || epic.Status == domain.IssueCanceled || epic.Status == domain.IssueFailed:
		http.Error(w, fmt.Sprintf("the issue is %s", epic.Status), http.StatusConflict)
		return
	case epic.SourceRef == "":
		http.Error(w, "the issue is not on its tracker, so there is nothing to hang the plan under", http.StatusConflict)
		return
	case s.Planner == nil:
		http.Error(w, "planning needs Temporal, which this control plane runs without", http.StatusServiceUnavailable)
		return
	case epic.PlanProposal != nil && epic.PlanProposal.State != domain.PlanRejected:
		http.Error(w, "a plan already waits for a decision in the approvals inbox", http.StatusConflict)
		return
	}
	if busy, err := s.planningNow(ctx, epic); err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	} else if busy {
		http.Error(w, "the planner is already working on this issue", http.StatusConflict)
		return
	}
	repo, err := s.Store.GetPrimaryRepoForProject(ctx, epic.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "the project has no repository", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !relationsOK(repo.Provider) {
		http.Error(w, noRelationsMessage, http.StatusUnprocessableEntity)
		return
	}
	if err := s.beginPlan(ctx, epic, repo, epic.PlanProposal, false); err != nil {
		s.Log.Warn("start plan", "issue", epic.Key, "error", err)
		http.Error(w, "could not start the planner: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.Log.Info("plan started", "issue", epic.Key, "by", actorName(r))
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(issueRef(epic))
}

// planEditRequest is the body of PUT /api/issues/{key}/plan.
type planEditRequest struct {
	Items []domain.PlanItem `json:"items"`
	// Edges are a split's dependencies (D198); a breakdown sends none.
	Edges []domain.PlanEdge `json:"edges"`
}

// editPlan saves a person's edits of a plan waiting for a decision: titles,
// bodies, removed items, parents and blockers (D178). PUT /api/issues/{key}/plan.
func (s *Server) editPlan(w http.ResponseWriter, r *http.Request) {
	var req planEditRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	epic, ok := s.planEpic(w, r)
	if !ok {
		return
	}
	if epic.PlanProposal != nil && epic.PlanProposal.Kind == domain.PlanSplit {
		linked, err := s.Store.LinkedRepoNames(r.Context(), epic.ProjectID)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if err := domain.ValidateSplit(req.Items, req.Edges, linked); err != nil {
			http.Error(w, strings.TrimPrefix(err.Error(), "issue split: "), http.StatusBadRequest)
			return
		}
	} else if len(req.Edges) > 0 || slices.ContainsFunc(req.Items, func(it domain.PlanItem) bool { return it.Repository != "" || it.Contract != "" }) {
		http.Error(w, "only the split of a story has repositories, contracts and edges", http.StatusBadRequest)
		return
	} else if err := domain.ValidatePlanItems(req.Items); err != nil {
		http.Error(w, strings.TrimPrefix(err.Error(), "issue breakdown: "), http.StatusBadRequest)
		return
	}
	got, err := s.Store.EditPlan(r.Context(), epic.ID, req.Items, req.Edges, actorName(r))
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("plan edited", "issue", epic.Key, "items", len(got.Items), "by", actorName(r))
	writeJSONStatus(w, http.StatusOK, planOf(&got))
}

// planEpic reads the epic of a plan route, answering 404 when there is none.
func (s *Server) planEpic(w http.ResponseWriter, r *http.Request) (domain.Issue, bool) {
	epic, err := s.Store.GetIssueByKey(r.Context(), r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such issue", http.StatusNotFound)
		return domain.Issue{}, false
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return domain.Issue{}, false
	}
	return epic, true
}

// planDecisionRequest is the body of POST /api/issues/{key}/plan/decision.
type planDecisionRequest struct {
	Decision string `json:"decision"` // approve or reject
	Feedback string `json:"feedback"` // required to reject: what to change
}

// planDecisionReply says what a decision did.
type planDecisionReply struct {
	// Written are the issues an approval wrote, by item.
	Written  []planWrittenJSON `json:"written,omitempty"`
	Warnings []string          `json:"warnings,omitempty"`
	// Restarted is true when a rejection started the planner again.
	Restarted bool   `json:"restarted,omitempty"`
	Warning   string `json:"warning,omitempty"`
}

// decidePlan approves or rejects a plan (D178): POST /api/issues/{key}/plan/decision.
// Approving writes the issues, parents and blockers first, through the one
// write path to the git host of the project's primary repository; they are
// drafts and nothing starts by itself (D62). Rejecting sends the plan back and
// runs the planner again with the feedback.
func (s *Server) decidePlan(w http.ResponseWriter, r *http.Request) {
	var req planDecisionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	feedback := strings.TrimSpace(req.Feedback)
	switch {
	case len(feedback) > maxComment:
		http.Error(w, "feedback is too long", http.StatusBadRequest)
		return
	case req.Decision != "approve" && req.Decision != "reject":
		http.Error(w, `decision must be "approve" or "reject"`, http.StatusBadRequest)
		return
	case req.Decision == "reject" && feedback == "":
		http.Error(w, "say what to change in the feedback", http.StatusBadRequest)
		return
	}
	epic, ok := s.planEpic(w, r)
	if !ok {
		return
	}
	if req.Decision == "approve" {
		s.approvePlan(w, r, epic)
		return
	}
	s.rejectPlan(w, r, epic, feedback)
}

func (s *Server) rejectPlan(w http.ResponseWriter, r *http.Request, epic domain.Issue, feedback string) {
	ctx, by := r.Context(), actorName(r)
	rejected, err := s.Store.RejectPlan(ctx, epic.ID, fmt.Sprintf("%s (%s)", feedback, by))
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("plan rejected", "issue", epic.Key, "by", by)
	var reply planDecisionReply
	repo, err := s.Store.GetPrimaryRepoForProject(ctx, epic.ProjectID)
	switch {
	case s.Planner == nil:
		reply.Warning = "the plan was sent back, but this control plane cannot run the planner again"
	case err != nil:
		reply.Warning = "the plan was sent back, but the planner could not start: " + err.Error()
	default:
		if err := s.beginPlan(ctx, epic, repo, &rejected, rejected.Kind == domain.PlanSplit); err != nil {
			s.Log.Warn("restart plan", "issue", epic.Key, "error", err)
			reply.Warning = "the plan was sent back, but the planner could not start: " + err.Error() + "; plan the epic again to retry"
		} else {
			reply.Restarted = true
		}
	}
	writeJSONStatus(w, http.StatusOK, reply)
}

func (s *Server) approvePlan(w http.ResponseWriter, r *http.Request, epic domain.Issue) {
	pw := s.planWriter()
	if pw == nil {
		http.Error(w, "no git connection is configured to write issues", http.StatusServiceUnavailable)
		return
	}
	repo, err := s.Store.GetPrimaryRepoForProject(r.Context(), epic.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "the project has no repository to write the issues to", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !relationsOK(repo.Provider) {
		http.Error(w, noRelationsMessage, http.StatusUnprocessableEntity)
		return
	}
	if p := epic.PlanProposal; p != nil && p.Kind == domain.PlanSplit {
		// A repository unlinked since the split was saved must not be written.
		linked, err := s.Store.LinkedRepoNames(r.Context(), epic.ProjectID)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if err := domain.ValidateSplit(p.Items, p.Edges, linked); err != nil {
			http.Error(w, "the split no longer holds: "+strings.TrimPrefix(err.Error(), "issue split: "), http.StatusConflict)
			return
		}
	}
	by := actorName(r)
	claimed, proposal, err := s.Store.ClaimPlanApproval(r.Context(), epic.ID, by, time.Now())
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}

	// The writes outlive a closed browser tab: stopping half way leaves a plan
	// that a retry continues, but finishing is what the approver asked for.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), maxPlanWrite)
	defer cancel()
	warnings, werr := pw.WritePlan(ctx, s.Store, claimed, proposal, by)
	if werr != nil {
		s.Log.Warn("write plan", "issue", epic.Key, "error", werr)
		if err := s.Store.StopPlanApproval(context.WithoutCancel(r.Context()), epic.ID, werr.Error()); err != nil {
			s.Log.Warn("stop plan approval", "issue", epic.Key, "error", err)
		}
		status := http.StatusBadGateway
		if errors.Is(werr, domain.ErrIssueRelationUnsupported) {
			status = http.StatusUnprocessableEntity
		}
		http.Error(w, "could not write every issue; approve again to continue after the ones written: "+werr.Error(), status)
		return
	}
	done, _ := s.Store.GetIssue(r.Context(), epic.ID)
	if err := s.Store.FinishPlanApproval(context.WithoutCancel(r.Context()), epic.ID); err != nil {
		s.Log.Warn("finish plan approval", "issue", epic.Key, "error", err)
	}
	s.Log.Info("plan approved", "issue", epic.Key, "items", len(proposal.Items), "by", by)
	reply := planDecisionReply{Warnings: warnings}
	if done.PlanProposal != nil {
		reply.Written = planOf(done.PlanProposal).Written
	}
	writeJSONStatus(w, http.StatusOK, reply)
}

// planWriter is the configured plan writer, else the issue writer over the
// connection router.
func (s *Server) planWriter() planWriter {
	if s.PlanWriter != nil {
		return s.PlanWriter
	}
	if wr, ok := s.writer().(planWriter); ok {
		return wr
	}
	return nil
}

// ideaRequest is the body of POST /api/projects/{project}/ideas.
type ideaRequest struct {
	Idea string `json:"idea"`
}

const (
	maxIdeaTitle = 100
	maxIdea      = 20000
)

// ideaTitle is the epic's title for an idea: its first line, without Markdown
// heading marks, cut at a word.
func ideaTitle(idea string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(idea), "\n")
	line = strings.TrimSpace(strings.TrimLeft(line, "# "))
	if utf8.RuneCountInString(line) <= maxIdeaTitle {
		return line
	}
	cut := []rune(line)[:maxIdeaTitle]
	if i := strings.LastIndex(string(cut), " "); i > maxIdeaTitle/2 {
		return string(cut)[:i] + "…"
	}
	return string(cut) + "…"
}

// planIdea turns a rough idea into an epic written to the git host and plans it:
// POST /api/projects/{project}/ideas (D178). The epic is written first, so the
// plan has an issue to hang its run, its feedback and its children on; a plan
// that is never approved leaves a draft epic, which a person cancels like any.
func (s *Server) planIdea(w http.ResponseWriter, r *http.Request) {
	var req ideaRequest
	if !decodeJSON(w, r, &req) {
		return
	}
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
	idea := strings.TrimSpace(req.Idea)
	switch {
	case idea == "":
		http.Error(w, "describe the idea", http.StatusBadRequest)
		return
	case len(idea) > maxIdea:
		http.Error(w, fmt.Sprintf("the idea is longer than %d bytes", maxIdea), http.StatusBadRequest)
		return
	case s.Planner == nil:
		http.Error(w, "planning needs Temporal, which this control plane runs without", http.StatusServiceUnavailable)
		return
	}
	wr := s.writer()
	if wr == nil {
		http.Error(w, "no git connection is configured to write issues", http.StatusServiceUnavailable)
		return
	}
	repo, err := s.Store.GetPrimaryRepoForProject(ctx, p.ID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "the project has no repository to write the epic to", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !relationsOK(repo.Provider) {
		http.Error(w, noRelationsMessage, http.StatusUnprocessableEntity)
		return
	}
	by := actorName(r)
	res, err := wr.Write(ctx, issuewrite.Request{ProjectID: p.ID, Type: domain.IssueEpic, Title: ideaTitle(idea), Body: idea, CreatedBy: by})
	if err != nil {
		s.Log.Warn("write idea epic", "project", p.Name, "repo", repo.FullName, "error", err)
		http.Error(w, "could not write the epic: "+err.Error(), http.StatusBadGateway)
		return
	}
	warning := res.Warning
	if err := s.beginPlan(ctx, res.Issue, repo, nil, false); err != nil {
		s.Log.Warn("start plan of an idea", "issue", res.Issue.Key, "error", err)
		warning = strings.TrimSpace(warning + " The epic was written, but the planner could not start: " + err.Error() + "; press Plan on it to retry.")
	}
	detail, err := s.issueDetail(ctx, res.Issue)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("idea planned", "issue", res.Issue.Key, "by", by)
	writeJSONStatus(w, http.StatusCreated, newIssueReply{issueDetailJSON: detail, Warning: warning})
}
