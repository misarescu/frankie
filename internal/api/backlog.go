package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// backlogRequest names the drafts a backlog action acts on (D227).
type backlogRequest struct {
	Keys []string `json:"keys"`
}

// backlogResponse says which issues an action changed. Kept is the draft that
// merging duplicates kept; Warning says what did not reach the git host.
type backlogResponse struct {
	Changed []string `json:"changed"`
	Kept    string   `json:"kept,omitempty"`
	Warning string   `json:"warning,omitempty"`
}

// backlogKeys reads and resolves the drafts of a backlog action, answering the
// error itself when it cannot.
func (s *Server) backlogKeys(w http.ResponseWriter, r *http.Request) ([]uuid.UUID, bool) {
	var req backlogRequest
	if !decodeJSON(w, r, &req) {
		return nil, false
	}
	if len(req.Keys) == 0 || len(req.Keys) > maxStartKeys {
		http.Error(w, fmt.Sprintf("keys must name 1 to %d drafts", maxStartKeys), http.StatusBadRequest)
		return nil, false
	}
	return s.issueIDs(w, r, req.Keys)
}

// backlogError answers a refused backlog action: 409 for an issue that is not
// a draft or cannot be closed, 500 otherwise.
func backlogError(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrNotADraft) || errors.Is(err, domain.ErrCannotClose) || errors.Is(err, store.ErrConflict) {
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	}
	http.Error(w, "store error", http.StatusInternalServerError)
}

// markReady approves drafts' specs as written: POST /api/issues/ready (D227).
func (s *Server) markReady(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.backlogKeys(w, r)
	if !ok {
		return
	}
	issues, err := s.Store.MarkDraftsReady(r.Context(), ids, actorName(r))
	if err != nil {
		backlogError(w, err)
		return
	}
	writeJSON(w, backlogResponse{Changed: issueKeys(issues)})
}

// archiveDrafts cancels drafts: POST /api/issues/archive (D227).
func (s *Server) archiveDrafts(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.backlogKeys(w, r)
	if !ok {
		return
	}
	issues, err := s.Store.ArchiveDrafts(r.Context(), ids, actorName(r))
	if err != nil {
		backlogError(w, err)
		return
	}
	writeJSON(w, backlogResponse{Changed: issueKeys(issues)})
}

// mergeDuplicates keeps the oldest draft and cancels the others as its
// duplicates, then tells the kept issue at its git host what was merged into
// it: POST /api/issues/merge-duplicates (D227).
func (s *Server) mergeDuplicates(w http.ResponseWriter, r *http.Request) {
	ids, ok := s.backlogKeys(w, r)
	if !ok {
		return
	}
	kept, dups, err := s.Store.MergeDuplicates(r.Context(), ids, actorName(r))
	if err != nil {
		backlogError(w, err)
		return
	}
	writeJSON(w, backlogResponse{Changed: issueKeys(dups), Kept: kept.Key, Warning: s.commentDuplicates(r.Context(), kept, dups)})
}

// commentDuplicates comments on the kept issue's provider issue; it returns a
// warning instead of failing, since the merge is done.
func (s *Server) commentDuplicates(ctx context.Context, kept domain.Issue, dups []domain.Issue) string {
	if kept.SourceRef == "" {
		return ""
	}
	src, err := s.trackerOf(ctx, kept.ProjectID)
	if err != nil {
		s.Log.Warn("find the tracker of a kept issue", "issue", kept.Key, "error", err)
		return "the kept issue was not told: no tracker is available"
	}
	if err := src.Comment(ctx, kept.SourceRef, domain.DuplicatesComment(dups)); err != nil {
		s.Log.Warn("comment merged duplicates", "issue", kept.Key, "error", err)
		return "merged, but commenting on " + kept.Key + " failed: " + err.Error()
	}
	return ""
}

func issueKeys(issues []domain.Issue) []string {
	out := make([]string, len(issues))
	for i, is := range issues {
		out[i] = is.Key
	}
	return out
}
