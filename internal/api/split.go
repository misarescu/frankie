package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// splitBlocker says why an issue cannot be split now, or "" when it can (D198,
// D214: any leaf that is not a bug).
// The split is a plan proposal on the story (D178): same planner, same inbox,
// same approval; only the story and the repositories it spans differ.
func (s *Server) splitBlocker(ctx context.Context, story domain.Issue) (reason string, status int, err error) {
	switch {
	case story.Type == domain.IssueBug:
		return "a bug is not split across repositories", http.StatusUnprocessableEntity, nil
	case story.Status == domain.IssueMerged || story.Status == domain.IssueReleased || story.Status == domain.IssueDone || story.Status == domain.IssueCanceled || story.Status == domain.IssueFailed:
		return fmt.Sprintf("the issue is %s", story.Status), http.StatusConflict, nil
	case story.SourceRef == "":
		return "the issue is not on its tracker, so there is nothing to hang the sub-issues under", http.StatusConflict, nil
	case s.Planner == nil:
		return "planning needs Temporal, which this control plane runs without", http.StatusServiceUnavailable, nil
	case story.PlanProposal != nil && story.PlanProposal.State != domain.PlanRejected:
		return "a plan already waits for a decision in the approvals inbox", http.StatusConflict, nil
	}
	children, err := s.Store.ListIssueChildren(ctx, story.ID)
	if err != nil {
		return "", 0, err
	}
	for _, c := range children {
		if c.Status != domain.IssueCanceled {
			return fmt.Sprintf("the issue already has issues under it (%s); only an issue with none is split", c.Key), http.StatusConflict, nil
		}
	}
	linked, err := s.Store.LinkedRepoNames(ctx, story.ProjectID)
	if err != nil {
		return "", 0, err
	}
	if len(linked) < 2 {
		return "the project links one repository, so there is nothing to split across", http.StatusUnprocessableEntity, nil
	}
	if busy, err := s.planningNow(ctx, story); err != nil {
		return "", 0, err
	} else if busy {
		return "the planner is already working on this issue", http.StatusConflict, nil
	}
	return "", 0, nil
}

// beginSplit starts the planner on a story to split it across the project's
// repositories.
func (s *Server) beginSplit(ctx context.Context, story domain.Issue) error {
	repo, err := s.Store.GetPrimaryRepoForProject(ctx, story.ProjectID)
	if err != nil {
		return fmt.Errorf("the project has no repository: %w", err)
	}
	if !repo.Provider.KeepsRelations() {
		return errors.New(domain.NoRelationsMessage)
	}
	return s.beginPlan(ctx, story, repo, story.PlanProposal, true)
}

// startSplit asks the planner to split a story into one sub-issue per
// repository it spans: POST /api/issues/{key}/split. The proposal waits in the
// approvals inbox, where a person edits and approves it (D198).
func (s *Server) startSplit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	story, ok := s.planEpic(w, r)
	if !ok {
		return
	}
	reason, status, err := s.splitBlocker(ctx, story)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if reason != "" {
		http.Error(w, reason, status)
		return
	}
	if err := s.beginSplit(ctx, story); err != nil {
		s.Log.Warn("start split", "issue", story.Key, "error", err)
		status := http.StatusBadGateway
		if strings.Contains(err.Error(), domain.NoRelationsMessage) {
			status = http.StatusUnprocessableEntity
		}
		http.Error(w, "could not start the planner: "+err.Error(), status)
		return
	}
	s.Log.Info("split started", "issue", story.Key, "by", actorName(r))
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(issueRef(story))
}

// splitForStart answers a start request that the store refused because stories
// under it span several repositories (D198): the planner is asked to propose
// their splits, the ones that have none yet, and the reply tells the person to
// approve them and start again. Nothing is started.
func (s *Server) splitForStart(ctx context.Context, need *store.SplitNeededError) string {
	var started, waiting, failed []string
	for _, st := range need.Stories {
		cur, err := s.Store.GetIssue(ctx, st.ID)
		if err != nil {
			failed = append(failed, st.Key)
			continue
		}
		if cur.PlanProposal != nil && cur.PlanProposal.State != domain.PlanRejected {
			waiting = append(waiting, st.Key)
			continue
		}
		if reason, _, err := s.splitBlocker(ctx, cur); err != nil || reason != "" {
			if err == nil && strings.Contains(reason, "planner is already working") {
				started = append(started, st.Key)
			} else {
				failed = append(failed, st.Key)
			}
			continue
		}
		if err := s.beginSplit(ctx, cur); err != nil {
			s.Log.Warn("start split for a start request", "issue", cur.Key, "error", err)
			failed = append(failed, st.Key)
			continue
		}
		started = append(started, st.Key)
	}
	var b strings.Builder
	if len(started) > 0 {
		fmt.Fprintf(&b, " The planner is proposing the split of %s.", strings.Join(started, ", "))
	}
	if len(waiting) > 0 {
		fmt.Fprintf(&b, " The split of %s waits in the approvals inbox.", strings.Join(waiting, ", "))
	}
	if len(failed) > 0 {
		fmt.Fprintf(&b, " Split %s from its page: the planner could not be started for it.", strings.Join(failed, ", "))
	}
	if len(started)+len(waiting) > 0 {
		b.WriteString(" Approve it there, then start again.")
	}
	return b.String()
}
