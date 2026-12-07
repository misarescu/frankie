package api

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow"
)

// Signaler delivers a signal to a running workflow; the Temporal client is one.
type Signaler interface {
	SignalWorkflow(ctx context.Context, workflowID, runID, signalName string, arg any) error
}

// approvalJSON is a pending approval as the inbox shows it.
type approvalJSON struct {
	StepRunID        uuid.UUID `json:"step_run_id"`
	RunID            uuid.UUID `json:"run_id"`
	Step             string    `json:"step"`
	IssueKey         string    `json:"issue_key"`
	IssueTitle       string    `json:"issue_title"`
	Reason           string    `json:"reason"`
	CommitSHA        string    `json:"commit_sha,omitempty"`
	ChangeRequestURL string    `json:"change_request_url,omitempty"`
	ExpiresAt        time.Time `json:"expires_at"`
	CreatedAt        time.Time `json:"created_at"`
	// CanRequestChanges: the gate also takes "request-changes" (D92).
	CanRequestChanges bool `json:"can_request_changes,omitempty"`
	// Advice is what the release agent proposed for the gate (M17, D211); the
	// person still decides.
	Advice *adviceJSON `json:"advice,omitempty"`
	// FlagProject is the key prefix of the project whose flag a rollout gate is
	// about (D161); only on those.
	FlagProject string `json:"flag_project,omitempty"`
	// Project is the key prefix of the project the gate belongs to (D187); of
	// the first when a preview check's repository is linked by several.
	Project string `json:"project"`
	// On a release gate (D139, D252, D281): Release is the gate's release and
	// ReleaseStages its deployments to the stages before the gate's, with
	// their verifications. VerifyTarget is the Verify target of the nearest
	// earlier stage that has one; Verify is the run the release started on it,
	// in any status, or else the target's latest finished run, absent while
	// the target has not run, and VerifyOnRelease says whether that run tested
	// Release.
	Release         *verifyReleaseJSON `json:"release,omitempty"`
	ReleaseStages   []deploymentJSON   `json:"release_stages,omitempty"`
	VerifyTarget    string             `json:"verify_target,omitempty"`
	Verify          *verifyRunJSON     `json:"verify,omitempty"`
	VerifyOnRelease bool               `json:"verify_on_release,omitempty"`
}

// adviceJSON is the release agent's proposal for a gate.
type adviceJSON struct {
	By       string    `json:"by"`
	Decision string    `json:"decision"` // advance or hold
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
}

func adviceOf(a *domain.Advice) *adviceJSON {
	if a == nil {
		return nil
	}
	return &adviceJSON{By: a.By, Decision: a.Decision, Reason: a.Reason, At: a.At}
}

// listApprovals is the approvals inbox: human gates waiting for a decision.
func (s *Server) listApprovals(w http.ResponseWriter, r *http.Request) {
	pending, err := s.Store.ListPendingApprovals(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	visibleAll, visible, err := s.visibleProjects(r.Context())
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	runIDs := make([]uuid.UUID, len(pending))
	for i, p := range pending {
		runIDs[i] = p.RunID
	}
	owners, err := s.runOwners(r.Context(), runIDs)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	out := make([]approvalJSON, 0, len(pending))
	configs := map[uuid.UUID]config.Project{}
	for _, p := range pending {
		if !sees(visibleAll, visible, owners[p.RunID].ids...) {
			continue
		}
		var gc *gateChecks
		if strings.HasPrefix(p.IssueKey, "release-") {
			if gc, err = s.checksOfGate(r.Context(), p.RunID, p.StepID, configs); err != nil {
				http.Error(w, "store error", http.StatusInternalServerError)
				return
			}
		}
		a := approvalJSON{Project: owners[p.RunID].prefix, StepRunID: p.StepRunID, RunID: p.RunID, Step: p.StepID, IssueKey: p.IssueKey,
			IssueTitle: p.IssueTitle, FlagProject: p.FlagProject, Reason: p.Reason, CommitSHA: p.CommitSHA, ChangeRequestURL: p.ChangeRequestURL,
			ExpiresAt: p.ExpiresAt, CreatedAt: p.CreatedAt, CanRequestChanges: p.CanRequestChanges, Advice: adviceOf(p.Advice)}
		if gc != nil {
			a.Release, a.ReleaseStages = gc.Release, gc.Stages
			a.VerifyTarget, a.Verify, a.VerifyOnRelease = gc.Target, gc.Run, gc.OnRelease
		}
		out = append(out, a)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// decisionRequest is the body of POST /api/gates/{id}/decision.
type decisionRequest struct {
	Decision string `json:"decision"` // approve, reject, or request-changes where the gate allows it (D92)
	Comment  string `json:"comment"`
	By       string `json:"by"` // who decides; until auth exists (open question 7) the client says
}

const (
	maxDecisionBody = 16 << 10
	maxComment      = 4000
)

// decideGate sends a person's decision on a pending human gate to the run's
// workflow (FR-WF-3). The workflow records it; a second decision on the same
// gate finds it no longer pending. Only JSON bodies are accepted, so a
// cross-site form cannot post one.
func (s *Server) decideGate(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid gate id", http.StatusBadRequest)
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	var req decisionRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDecisionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.Comment = strings.TrimSpace(req.Comment)
	switch {
	case req.Decision != "approve" && req.Decision != "reject" && req.Decision != workflow.DecisionRequestChanges:
		http.Error(w, `decision must be "approve", "reject" or "request-changes"`, http.StatusBadRequest)
		return
	case req.Decision == workflow.DecisionRequestChanges && req.Comment == "":
		http.Error(w, "requesting changes needs a comment saying which", http.StatusBadRequest)
		return
	case len(req.Comment) > maxComment:
		http.Error(w, "comment is too long", http.StatusBadRequest)
		return
	}
	by := actorName(r)
	if s.Signaler == nil {
		http.Error(w, "workflows are not running", http.StatusServiceUnavailable)
		return
	}

	p, err := s.Store.GetPendingApproval(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if _, err := s.Store.GetApproval(r.Context(), id); err == nil {
			http.Error(w, "the gate was already decided", http.StatusConflict)
		} else {
			http.NotFound(w, r)
		}
		return
	case err != nil:
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if req.Decision == workflow.DecisionRequestChanges && !p.CanRequestChanges {
		http.Error(w, "this gate can only be approved or rejected", http.StatusBadRequest)
		return
	}
	decision := workflow.HumanDecision{StepRunID: id.String(), Approved: req.Decision == "approve", By: by, Comment: req.Comment}
	if req.Decision == workflow.DecisionRequestChanges {
		decision.Action = workflow.DecisionRequestChanges
	}
	if err := s.Signaler.SignalWorkflow(r.Context(), p.TemporalWorkflowID, p.TemporalRunID, workflow.HumanDecisionSignal, decision); err != nil {
		s.Log.Warn("signal human decision", "gate", id, "error", err)
		http.Error(w, "could not reach the run's workflow", http.StatusBadGateway)
		return
	}
	s.Log.Info("human decision sent", "gate", id, "issue", p.IssueKey, "decision", req.Decision, "by", by)
	w.WriteHeader(http.StatusAccepted)
}
