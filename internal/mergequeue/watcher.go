// Package mergequeue will hold the per-repo merge queue (M6, docs/spec/06). Until
// then it watches change requests that people merge on the provider (D61), so an
// issue whose change request is merged reaches merged and its dependents can start.
package mergequeue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/store"
)

// ChangeRequestSource reads a change request's state from its provider.
type ChangeRequestSource interface {
	ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error)
}

// Watcher polls the open change requests of issues waiting for a person.
type Watcher struct {
	Store    *store.Store
	Source   ChangeRequestSource
	Interval time.Duration
	// Hints, when set, runs Poll at once when a change request changed on its
	// provider (D155); the interval poll stays the reconciler.
	Hints *hints.Bus
	// OnMerged, when set, is told of each change request a person merged, once
	// it is recorded and its issue moved: the control plane asks for the release
	// an issue's dependents wait for (D199). Its failure is logged: the next
	// release carries the merge all the same.
	OnMerged func(ctx context.Context, cr domain.ChangeRequest, is domain.Issue) error
	Log      *slog.Logger
}

// Run polls until ctx ends, and polls early when a change request changed.
func (w *Watcher) Run(ctx context.Context) {
	sub := w.Hints.Subscribe(hints.Filter{Kinds: []domain.HintKind{domain.HintChangeRequest}})
	defer sub.Close()
	for {
		if err := w.Poll(ctx); err != nil {
			w.Log.Warn("change request watch", "error", err)
		}
		if _, err := sub.Wait(ctx, w.Interval, nil); err != nil {
			return
		}
	}
}

// Poll checks each watched change request once: a merged one moves its issue to
// merged; one closed without a merge is recorded and its issue left as it is
// (open question 11). Nothing is watched, and nothing asked of the provider,
// unless an issue waits in awaiting_human with an open change request.
func (w *Watcher) Poll(ctx context.Context) error {
	crs, err := w.Store.ListChangeRequestsAwaitingMerge(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, cr := range crs {
		status, err := w.Source.ChangeRequestStatus(ctx, cr.Repo, cr.Number)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s#%d: %w", cr.Repo, cr.Number, err))
			continue
		}
		switch status {
		case domain.ChangeRequestMerged:
			is, err := w.Store.RecordChangeRequestMerged(ctx, cr.ID, "")
			if err != nil {
				errs = append(errs, err)
				continue
			}
			w.Log.Info("change request merged", "issue", is.Key, "change_request", cr.ProviderRef, "status", is.Status)
			if w.OnMerged != nil {
				if err := w.OnMerged(ctx, cr, is); err != nil {
					w.Log.Warn("change request merged: asking for its release", "issue", is.Key, "error", err)
				}
			}
		case domain.ChangeRequestClosed:
			if err := w.Store.RecordChangeRequestClosed(ctx, cr.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			w.Log.Info("change request closed without merging", "change_request", cr.ProviderRef)
		}
	}
	return errors.Join(errs...)
}
