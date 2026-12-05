package activities

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

type recordingStarter struct {
	starts []VerifyStart
	errs   map[string]error
}

func (r *recordingStarter) Start(_ context.Context, in VerifyStart) (uuid.UUID, error) {
	if err := r.errs[in.Target]; err != nil {
		return uuid.Nil, err
	}
	r.starts = append(r.starts, in)
	return uuid.New(), nil
}

// M20, D250: a stage that passed starts its targets with trigger release; a busy
// or unknown target is skipped, and another failure is reported after the rest
// were tried.
func TestStartVerifyRuns(t *testing.T) {
	f := newReleaseFixture(t, "stages: [{name: staging, driver: flux}]")
	plan := f.prepare(t)
	rel := f.release(t, plan.ReleaseID)
	starter := &recordingStarter{errs: map[string]error{
		"busy":   fmt.Errorf("%w: run x", ErrVerifyTargetBusy),
		"gone":   fmt.Errorf("%w: gone", ErrVerifyTargetUnknown),
		"broken": errors.New("temporal down"),
	}}
	f.a.VerifyStarter = starter
	f.a.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err := activityEnv(f.a).ExecuteActivity(f.a.StartVerifyRuns, StartVerifyRunsRequest{ReleaseID: plan.ReleaseID, Stage: "staging",
		Targets: []string{"busy", "gone", "broken", "nightly"}})
	if err == nil {
		t.Error("a start that failed was not reported")
	}
	if len(starter.starts) != 1 {
		t.Fatalf("starts = %+v, want only nightly", starter.starts)
	}
	got := starter.starts[0]
	if got.Target != "nightly" || got.Trigger != domain.VerifyTriggerRelease || got.ReleaseID != rel.ID || got.ProjectID != rel.ProjectID {
		t.Errorf("start = %+v, want nightly, release trigger, the release and its project", got)
	}

	// Without a starter, or targets, nothing happens.
	f.a.VerifyStarter = nil
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.StartVerifyRuns, StartVerifyRunsRequest{ReleaseID: plan.ReleaseID, Targets: []string{"nightly"}}); err != nil {
		t.Errorf("no starter: %v", err)
	}
}
