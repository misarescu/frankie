package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// RevertStarter starts a person's revert of a merged issue (D228): the
// controlplane's starts the RevertIssue workflow.
type RevertStarter interface {
	StartRevert(ctx context.Context, in activities.RevertIssueInput) error
}

// maxRevertReason bounds why a change is reverted: it ends a commit message.
const maxRevertReason = 2000

// revertRequest is the body of POST /api/issues/{key}/revert.
type revertRequest struct {
	Reason string `json:"reason"`
}

// revertResponse names the change request the revert takes out.
type revertResponse struct {
	Key         string `json:"key"`
	Number      int    `json:"number"`
	ProviderRef string `json:"provider_ref"`
	Repo        string `json:"repo"`
}

// revertIssue takes a merged issue's change request back out (D228): POST
// /api/issues/{key}/revert {reason}. Frankie opens a change request that
// reverts it, which goes through the merge queue like any other; the reason
// is posted on it. A revert that cannot be made is refused with 409, and
// with 503 when workflows are not running.
func (s *Server) revertIssue(w http.ResponseWriter, r *http.Request) {
	var req revertRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Reason) > maxRevertReason {
		http.Error(w, "the reason is too long", http.StatusBadRequest)
		return
	}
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
	crs, err := s.Store.ListChangeRequestsForIssue(ctx, is.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	cr, err := domain.CheckRevert(is, crs, req.Reason)
	if errors.Is(err, domain.ErrCannotRevert) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if s.Reverter == nil {
		http.Error(w, "workflows are not running", http.StatusServiceUnavailable)
		return
	}
	by := actorName(r)
	err = s.Reverter.StartRevert(ctx, activities.RevertIssueInput{IssueID: is.ID.String(), IssueKey: is.Key, ChangeRequestID: cr.ID.String(),
		Reason: strings.TrimSpace(req.Reason), By: by})
	if err != nil {
		s.Log.Error("start revert", "issue", is.Key, "change_request", cr.Number, "err", err)
		http.Error(w, "could not start the revert: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.Log.Info("revert started", "issue", is.Key, "change_request", cr.Number, "by", by)
	writeJSONStatus(w, http.StatusAccepted, revertResponse{Key: is.Key, Number: cr.Number, ProviderRef: cr.ProviderRef, Repo: cr.Repo})
}
