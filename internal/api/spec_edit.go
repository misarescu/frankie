package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// maxSpecEditBody bounds an edit request: the spec, JSON escaped.
const maxSpecEditBody = 512 << 10

// issueTextSource is what editing a spec in the page needs from the issue's
// source (D153): the body update, and the comment that tells the source about an
// edit of Frankie's own copy. The connection router satisfies it.
type issueTextSource interface {
	UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error)
	Comment(ctx context.Context, ref, body string) error
}

// Spec edit modes: whose text an edit would change (D153).
const (
	specEditSource   = "source"   // a draft: the provider issue's body
	specEditProposal = "proposal" // the refiner's proposal waiting for approval
	specEditCopy     = "copy"     // Frankie's own copy
	specEditLocked   = "locked"   // not editable now; Reason says why
)

// specEditJSON says on the issue page whether and how its spec can be edited.
type specEditJSON struct {
	Mode   string `json:"mode"`
	Reason string `json:"reason,omitempty"`
}

// specEditLogJSON is one edit in the issue's Activity.
type specEditLogJSON struct {
	At   time.Time `json:"at"`
	By   string    `json:"by"`
	Kind string    `json:"kind"`
	Note string    `json:"note,omitempty"`
}

// specEditState decides how the issue's spec is edited now (D153): the same
// rules the PUT enforces, so the page offers an edit only where it can succeed.
func (s *Server) specEditState(ctx context.Context, is domain.Issue, activeRuns int) specEditJSON {
	switch {
	case is.Status == domain.IssueRefining && is.SpecProposal == nil:
		return specEditJSON{Mode: specEditLocked, Reason: "The refiner is writing its spec; editing is locked until it finishes."}
	case is.Status == domain.IssueRefining:
		return specEditJSON{Mode: specEditProposal}
	case is.Status == domain.IssueDraft && is.SourceRef != "":
		if is.SourceUpdatedAt == nil {
			return specEditJSON{Mode: specEditLocked, Reason: "Waiting for the next sync to read the source issue; edit it there meanwhile."}
		}
		if s.sourceKind(ctx, is.SourceRef) == domain.GitProviderBitbucket {
			return specEditJSON{Mode: specEditLocked, Reason: "Bitbucket issues cannot be edited from Frankie; edit the issue on Bitbucket."}
		}
		return specEditJSON{Mode: specEditSource}
	case activeRuns > 0 || is.Status == domain.IssueRunning || is.Status == domain.IssueAwaitingHuman:
		return specEditJSON{Mode: specEditLocked, Reason: "A run of this issue is active; editing opens again when it ends."}
	}
	return specEditJSON{Mode: specEditCopy}
}

// sourceKind is the kind of provider holding a source issue, or "" when it cannot be told.
func (s *Server) sourceKind(ctx context.Context, ref string) domain.GitProviderKind {
	if s.Router == nil {
		return ""
	}
	repo, _, ok := connectors.ParseIssueRef(ref)
	if !ok {
		return ""
	}
	p, err := s.Router.ProviderForRepo(ctx, repo)
	if err != nil {
		return ""
	}
	return p.ProviderKind()
}

// textSource is where body updates and comments go: the configured source, else the connection router.
func (s *Server) textSource() issueTextSource {
	if s.IssueText != nil {
		return s.IssueText
	}
	if s.Router != nil {
		return s.Router
	}
	return nil
}

// specEditRequest is the body of PUT /api/issues/{key}/spec.
type specEditRequest struct {
	Spec string `json:"spec"`
	// BaseUpdatedAt is the source issue's updated_at the page last saw
	// (source_updated_at of the issue detail); a draft's save is conditional on it.
	BaseUpdatedAt *time.Time `json:"base_updated_at"`
}

// specEditReply answers a saved edit.
type specEditReply struct {
	// Kind says whose text changed: source, proposal or copy.
	Kind string `json:"kind"`
	// Warning is set when the edit is saved but the comment telling the source
	// about it failed (D153 (4)).
	Warning string `json:"warning,omitempty"`
}

// sourceChangedReply is the 409 for a draft whose source issue changed since the
// page read it (D153 (1)): the newer text, so the person can decide.
type sourceChangedReply struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	Newer struct {
		Spec      string    `json:"spec"`
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"newer"`
}

func specEditError(w http.ResponseWriter, code int, format string, args ...any) {
	http.Error(w, fmt.Sprintf(format, args...), code)
}

// editSpec edits an issue's spec in the page (D153, D157): PUT /api/issues/{key}/spec.
// Whose text changes follows who owns it: a draft's body on the provider, the
// refiner's waiting proposal, or Frankie's copy once the factory owns it. Every
// edit is kept with the signed-in person for the issue's Activity.
func (s *Server) editSpec(w http.ResponseWriter, r *http.Request) {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	var req specEditRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSpecEditBody)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	switch {
	case strings.TrimSpace(req.Spec) == "":
		http.Error(w, "the spec cannot be empty", http.StatusBadRequest)
		return
	case len(req.Spec) > store.MaxSpecBytes:
		specEditError(w, http.StatusBadRequest, "the spec is longer than %d bytes", store.MaxSpecBytes)
		return
	}
	by := actorName(r)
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
	active, err := s.Store.CountActiveRuns(ctx, is.ID)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	state := s.specEditState(ctx, is, active)
	if state.Mode == specEditLocked {
		http.Error(w, state.Reason, http.StatusConflict)
		return
	}

	var reply specEditReply
	switch state.Mode {
	case specEditSource:
		reply, err = s.editSourceSpec(ctx, w, is, req, by)
	case specEditProposal:
		_, err = s.Store.EditSpecProposal(ctx, is.ID, req.Spec, by)
		reply.Kind = specEditProposal
	default:
		reply, err = s.editCopySpec(ctx, is, req.Spec, by)
	}
	switch {
	case err == nil:
	case errors.Is(err, errReplied):
		return
	case errors.Is(err, store.ErrConflict):
		http.Error(w, strings.TrimPrefix(err.Error(), "store: "), http.StatusConflict)
		return
	default:
		s.Log.Warn("edit spec", "issue", is.Key, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("spec edited", "issue", is.Key, "kind", reply.Kind, "by", by)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

// errReplied marks an error the handler already answered.
var errReplied = errors.New("replied")

// editSourceSpec writes a draft's new text to its provider issue, then keeps
// what the provider returned, so intake reads the same text back (D153 (1)).
func (s *Server) editSourceSpec(ctx context.Context, w http.ResponseWriter, is domain.Issue, req specEditRequest, by string) (specEditReply, error) {
	src := s.textSource()
	if src == nil {
		specEditError(w, http.StatusServiceUnavailable, "no git connection is configured to write the source issue")
		return specEditReply{}, errReplied
	}
	if req.BaseUpdatedAt == nil || req.BaseUpdatedAt.IsZero() {
		http.Error(w, "base_updated_at is required to edit a draft: reload the issue", http.StatusBadRequest)
		return specEditReply{}, errReplied
	}
	got, err := src.UpdateIssueBody(ctx, is.SourceRef, req.Spec, *req.BaseUpdatedAt)
	var changed *domain.IssueChangedError
	switch {
	case errors.As(err, &changed):
		var out sourceChangedReply
		out.Error, out.Code = "The issue changed on its source since you opened it.", "source_changed"
		out.Newer.Spec, out.Newer.UpdatedAt = changed.Newer.Body, changed.Newer.UpdatedAt
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(out)
		return specEditReply{}, errReplied
	case errors.Is(err, domain.ErrBodyUpdateUnsupported):
		http.Error(w, "Bitbucket issues cannot be edited from Frankie; edit the issue on Bitbucket.", http.StatusUnprocessableEntity)
		return specEditReply{}, errReplied
	case errors.Is(err, domain.ErrExternalIssueGone):
		http.Error(w, "the source issue is gone", http.StatusConflict)
		return specEditReply{}, errReplied
	case err != nil:
		s.Log.Warn("update source issue body", "issue", is.Key, "error", err)
		http.Error(w, "could not write the source issue: "+err.Error(), http.StatusBadGateway)
		return specEditReply{}, errReplied
	}
	at := got.UpdatedAt
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := s.Store.EditDraftSource(ctx, is.ID, got.Body, at, by); err != nil {
		if errors.Is(err, store.ErrConflict) {
			err = fmt.Errorf("%w; the source issue was updated, and the next sync will bring it in", err)
		}
		return specEditReply{}, err
	}
	return specEditReply{Kind: specEditSource}, nil
}

// editCopySpec changes Frankie's copy, and tells the source issue with a comment
// when it has one (D153 (4)). A failed comment does not undo the edit: it is
// kept with the edit and reported as a warning.
func (s *Server) editCopySpec(ctx context.Context, is domain.Issue, spec, by string) (specEditReply, error) {
	_, editID, err := s.Store.EditSpecCopy(ctx, is.ID, spec, by)
	if err != nil {
		return specEditReply{}, err
	}
	reply := specEditReply{Kind: specEditCopy}
	if is.SourceRef == "" {
		return reply, nil
	}
	src := s.textSource()
	if src == nil {
		reply.Warning = "the source issue was not told: no git connection is configured"
	} else if err := src.Comment(ctx, is.SourceRef, specEditComment(is.Key, by, spec)); err != nil {
		s.Log.Warn("comment spec edit on source issue", "issue", is.Key, "error", err)
		reply.Warning = "the edit is saved, but commenting on the source issue failed: " + err.Error()
	}
	if reply.Warning != "" {
		if err := s.Store.NoteSpecEdit(ctx, editID, reply.Warning); err != nil {
			s.Log.Warn("note spec edit", "issue", is.Key, "error", err)
		}
	}
	return reply, nil
}

// specEditComment is the comment an edit of Frankie's copy leaves on the source issue.
func specEditComment(key, by, spec string) string {
	return fmt.Sprintf("Frankie: %s edited the spec of %s in Frankie. The factory builds from this text now; the description above is unchanged.\n\n---\n\n%s", by, key, spec)
}
