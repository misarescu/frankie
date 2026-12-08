package activities

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store"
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

// M20, D250: a stage that passed starts its targets with trigger release,
// handing each the release's issues to prove (D286); a busy or unknown target
// is skipped, and another failure is reported after the rest were tried.
func TestStartVerifyRuns(t *testing.T) {
	f := newReleaseFixture(t, "stages: [{name: staging, driver: flux}]")
	bug, err := f.a.Store.CreateIssue(t.Context(), store.NewIssue{ProjectID: f.issue.ProjectID, Type: domain.IssueBug, Title: "Fix the login redirect",
		Status: domain.IssueReady, CreatedBy: "test", Spec: "Signing in redirects to /login instead of /home.",
		AcceptanceCriteria: []string{"Signing in lands on /home."}, Labels: []string{"bug", "needs-spec-approval"}, FlagName: "new-ui"})
	if err != nil {
		t.Fatal(err)
	}
	mergeIssueIn(t, f.a.Store, bug.ID, relRepo, relSHA, 1)
	plan := f.prepare(t)
	rel := f.release(t, plan.ReleaseID)
	if len(rel.IssueIDs) != 2 {
		t.Fatalf("release issues = %v, want the feature and the bug", rel.IssueIDs)
	}
	starter := &recordingStarter{errs: map[string]error{
		"busy":   fmt.Errorf("%w: run x", ErrVerifyTargetBusy),
		"gone":   fmt.Errorf("%w: gone", ErrVerifyTargetUnknown),
		"broken": errors.New("temporal down"),
	}}
	f.a.VerifyStarter = starter
	f.a.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err = activityEnv(f.a).ExecuteActivity(f.a.StartVerifyRuns, StartVerifyRunsRequest{ReleaseID: plan.ReleaseID, Stage: "staging",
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
	byKey := map[string]VerifyChangeInput{}
	for _, c := range got.Changes {
		byKey[c.Key] = c
	}
	wantByKey := map[string]VerifyChangeInput{
		f.issue.Key: {IssueID: f.issue.ID, Key: f.issue.Key, Title: f.issue.Title, Type: f.issue.Type, Labels: f.issue.Labels,
			Spec: f.issue.Spec, AcceptanceCriteria: f.issue.AcceptanceCriteria},
		bug.Key: {IssueID: bug.ID, Key: bug.Key, Title: bug.Title, Type: bug.Type, Labels: bug.Labels, Flag: bug.FlagName,
			Spec: bug.Spec, AcceptanceCriteria: bug.AcceptanceCriteria},
	}
	if !reflect.DeepEqual(byKey, wantByKey) {
		t.Errorf("changes = %+v, want %+v", got.Changes, wantByKey)
	}

	// Without a starter, or targets, nothing happens.
	f.a.VerifyStarter = nil
	if _, err := activityEnv(f.a).ExecuteActivity(f.a.StartVerifyRuns, StartVerifyRunsRequest{ReleaseID: plan.ReleaseID, Targets: []string{"nightly"}}); err != nil {
		t.Errorf("no starter: %v", err)
	}
}
