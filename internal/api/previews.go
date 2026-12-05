package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
)

// Preview environments in the API (M20.1, D219, D264).

type previewEntryJSON struct {
	Name string `json:"name"`
	// URL is the public address, https://<host>; empty while the control plane
	// has no preview domain.
	URL  string `json:"url"`
	Repo string `json:"repo"`
}

type previewHeadJSON struct {
	Repo   string `json:"repo"`
	Number int    `json:"number,omitempty"`
	SHA    string `json:"sha"`
	// Base: the repository runs its base branch because the change does not
	// touch it.
	Base bool `json:"base,omitempty"`
	// Deployed: this head is what the preview serves now.
	Deployed bool `json:"deployed"`
}

type previewChangeRequestJSON struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
}

type previewJSON struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	// Entries are the addresses people open, Heads what the preview should run.
	Entries        []previewEntryJSON         `json:"entries"`
	Heads          []previewHeadJSON          `json:"heads"`
	ChangeRequests []previewChangeRequestJSON `json:"change_requests"`
	LastPushAt     time.Time                  `json:"last_push_at"`
	ExpiresAt      time.Time                  `json:"expires_at"`
	QueuedAt       *time.Time                 `json:"queued_at,omitempty"`
	// QueuePosition is 1 for the preview that gets the next free place, only
	// while it is queued.
	QueuePosition int        `json:"queue_position,omitempty"`
	Error         string     `json:"error,omitempty"`
	RemoveReason  string     `json:"remove_reason,omitempty"`
	RemovedAt     *time.Time `json:"removed_at,omitempty"`
}

// previewsJSON is the previews page: what exists and the latest removed ones,
// and whether a person may extend or remove them.
type previewsJSON struct {
	Previews []previewJSON `json:"previews"`
	// TTL is how long an extension lasts, in seconds from now.
	TTLSeconds int64 `json:"ttl_seconds"`
}

// previewItems turns previews into their JSON, queue positions included.
func (s *Server) previewItems(ctx context.Context, ps []domain.Preview) []previewJSON {
	out := make([]previewJSON, len(ps))
	var queued []int
	for i, p := range ps {
		j := previewJSON{Key: p.Key, Status: string(p.Status), Entries: make([]previewEntryJSON, len(p.Entries)),
			Heads: make([]previewHeadJSON, len(p.Desired)), ChangeRequests: []previewChangeRequestJSON{},
			LastPushAt: p.LastPushAt, ExpiresAt: p.ExpiresAt, QueuedAt: p.QueuedAt, Error: p.Error, RemoveReason: string(p.RemoveReason), RemovedAt: p.RemovedAt}
		for n, e := range p.Entries {
			j.Entries[n] = previewEntryJSON{Name: e.Name, URL: e.URL(), Repo: e.Repo}
		}
		for n, h := range p.Desired {
			j.Heads[n] = previewHeadJSON{Repo: h.Repo, Number: h.Number, SHA: h.SHA, Base: h.Base,
				Deployed: slices.ContainsFunc(p.Deployed, func(d domain.PreviewHead) bool { return d.Repo == h.Repo && d.SHA == h.SHA })}
			if h.Base || h.Number < 1 {
				continue
			}
			cr := previewChangeRequestJSON{Repo: h.Repo, Number: h.Number}
			if ref, err := s.Store.ChangeRequestRef(ctx, h.Repo, h.Number); err == nil {
				cr.URL = ref
			} else if !errors.Is(err, store.ErrNotFound) {
				s.Log.Warn("preview change request ref", "preview", p.Key, "repo", h.Repo, "error", err)
			}
			j.ChangeRequests = append(j.ChangeRequests, cr)
		}
		if p.Status == domain.PreviewQueued {
			queued = append(queued, i)
		}
		out[i] = j
	}
	slices.SortStableFunc(queued, func(a, b int) int { return queuedAt(ps[a]).Compare(queuedAt(ps[b])) })
	for n, i := range queued {
		out[i].QueuePosition = n + 1
	}
	return out
}

func queuedAt(p domain.Preview) time.Time {
	if p.QueuedAt != nil {
		return *p.QueuedAt
	}
	return p.CreatedAt
}

// previewTTL is how long an extension lasts: the preview stage's ttl at the
// primary repository's base head, 72 hours when the config cannot be read.
func (s *Server) previewTTL(r *http.Request, p domain.Project) time.Duration {
	ttl := time.Duration(config.DefaultPreviewTTL)
	src, err := s.readVerifySource(r.Context(), p.ID, false)
	if src.Repo == "" {
		if err != nil {
			s.Log.Warn("preview ttl: config not read, using the default", "project", p.Name, "error", err)
		}
		return ttl
	}
	for _, st := range src.Project.Stages {
		if st.Preview != nil {
			return time.Duration(st.PreviewSettings(src.Repo).TTL)
		}
	}
	return ttl
}

// listPreviews lists a project's previews: GET /api/projects/{project}/previews.
// The ones that exist come first, oldest first, then the latest removed (D264).
func (s *Server) listPreviews(w http.ResponseWriter, r *http.Request) {
	p, ok, err := s.projectByPrefix(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	ps, err := s.Store.ListPreviews(r.Context(), p.ID, true)
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, previewsJSON{Previews: s.previewItems(r.Context(), ps), TTLSeconds: int64(s.previewTTL(r, p) / time.Second)})
}

// previewOf finds the project's preview by its key, writing the error response
// when there is none.
func (s *Server) previewOf(w http.ResponseWriter, r *http.Request) (domain.Project, domain.Preview, bool) {
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return p, domain.Preview{}, false
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return p, domain.Preview{}, false
	}
	pv, err := s.Store.GetPreviewByKey(ctx, r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && pv.ProjectID != p.ID) {
		http.Error(w, "no such preview", http.StatusNotFound)
		return p, pv, false
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return p, pv, false
	}
	return p, pv, true
}

// extendPreview keeps a preview for the project's ttl from now:
// POST /api/projects/{project}/previews/{key}/extend. A preview that is being
// removed or is gone is 409; one that already lives longer keeps its expiry.
func (s *Server) extendPreview(w http.ResponseWriter, r *http.Request) {
	p, pv, ok := s.previewOf(w, r)
	if !ok {
		return
	}
	if !pv.Status.Active() || pv.Status == domain.PreviewRemoving {
		http.Error(w, "the preview is "+string(pv.Status), http.StatusConflict)
		return
	}
	got, err := s.Store.ExtendPreview(r.Context(), pv.ID, time.Now().Add(s.previewTTL(r, p)))
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "the preview is going away", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("preview extended", "project", p.Name, "preview", got.Key, "until", got.ExpiresAt, "by", actorName(r))
	writeJSON(w, s.previewItems(r.Context(), []domain.Preview{got})[0])
}

// removePreview takes a preview down, whoever made room for it or not:
// POST /api/projects/{project}/previews/{key}/remove. The preview moves to
// removing with the reason evicted and the reconciler removes it; the project's
// next queued preview then gets its place (D264).
func (s *Server) removePreview(w http.ResponseWriter, r *http.Request) {
	p, pv, ok := s.previewOf(w, r)
	if !ok {
		return
	}
	if !pv.Status.CanMoveTo(domain.PreviewRemoving) {
		http.Error(w, "the preview is "+string(pv.Status), http.StatusConflict)
		return
	}
	got, err := s.Store.TransitionPreview(r.Context(), pv.ID, pv.Status, domain.PreviewRemoving,
		store.PreviewUpdate{Error: pv.Error, RemoveReason: domain.PreviewRemovedEvicted})
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "the preview changed; try again", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("preview evicted", "project", p.Name, "preview", got.Key, "by", actorName(r))
	writeJSON(w, s.previewItems(r.Context(), []domain.Preview{got})[0])
}
