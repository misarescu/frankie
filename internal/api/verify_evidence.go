package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/store"
)

// locateVerifyEvidence finds the project of the route's {id} evidence: its
// Verify run's. Evidence that does not exist is found in no project, and the
// handler answers 404.
func locateVerifyEvidence(s *Server, r *http.Request) (located, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return located{}, nil
	}
	e, err := s.Store.GetVerifyEvidence(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	vr, err := s.Store.GetVerifyRun(r.Context(), e.VerifyRunID)
	if errors.Is(err, store.ErrNotFound) {
		return located{}, nil
	}
	if err != nil {
		return located{}, err
	}
	return located{all: []uuid.UUID{vr.ProjectID}}, nil
}

// getVerifyEvidence streams a piece of a Verify run's evidence (M20, D216,
// D249): GET /api/verify/evidence/{id}. A person who sees the run's project
// sees it. It is 404 when the deployment keeps no evidence, when the evidence
// does not exist, and when its object is gone.
//
// What an agent saved is untrusted. The activity that recorded the file kept
// it as an image the browser draws or as plain text or opaque bytes, and the
// answer says so again: the type is not sniffed, the page cannot run, and only
// an image is shown inline.
func (s *Server) getVerifyEvidence(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "evidence not found", http.StatusNotFound)
		return
	}
	if s.Objects == nil {
		http.Error(w, "this deployment keeps no evidence", http.StatusNotFound)
		return
	}
	e, err := s.Store.GetVerifyEvidence(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "evidence not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	body, info, err := s.Objects.Get(r.Context(), e.ObjectKey)
	if errors.Is(err, objectstore.ErrNotFound) {
		http.Error(w, "evidence not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.Log.Error("read evidence", "evidence", id, "err", err)
		http.Error(w, "could not read the evidence", http.StatusBadGateway)
		return
	}
	defer func() { _ = body.Close() }()

	h := w.Header()
	h.Set("Content-Type", e.ContentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, max-age=3600")
	if size := cmpSize(info.Size, e.SizeBytes); size > 0 {
		h.Set("Content-Length", strconv.FormatInt(size, 10))
	}
	// Images and plain text are shown where they are opened; opaque bytes are
	// saved.
	disposition := "attachment"
	if strings.HasPrefix(e.ContentType, "image/") || strings.HasPrefix(e.ContentType, "text/plain") {
		disposition = "inline"
	}
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": evidenceFilename(e)}))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
}

// cmpSize is the size the store reports, or the one recorded when it reports
// none.
func cmpSize(stored, recorded int64) int64 {
	if stored > 0 {
		return stored
	}
	return recorded
}

// evidenceFilename names a download after the evidence and its kind of file.
func evidenceFilename(e store.VerifyEvidence) string {
	ext := e.ObjectKey[strings.LastIndexByte(e.ObjectKey, '.')+1:]
	return "evidence-" + e.ID.String() + "." + ext
}
