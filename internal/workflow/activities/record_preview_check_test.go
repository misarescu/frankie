package activities

import (
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// D158: a check that ends ends its run too, with the run's status following
// the outcome, and the first outcome stands.
func TestRecordPreviewCheck(t *testing.T) {
	for _, tt := range []struct {
		status domain.PreviewCheckStatus
		run    domain.ExecStatus
	}{
		{domain.PreviewCheckPassed, domain.ExecSucceeded},
		{domain.PreviewCheckFailed, domain.ExecFailed},
		{domain.PreviewCheckInconclusive, domain.ExecFailed},
		{domain.PreviewCheckRejected, domain.ExecFailed},
		{domain.PreviewCheckCanceled, domain.ExecCanceled},
	} {
		t.Run(string(tt.status), func(t *testing.T) {
			a := &Activities{Store: storetest.New(t), Log: quietLog()}
			started := startOutsideCheck(t, a)
			up := PreviewCheckUpdate{CheckID: started.CheckID, Status: tt.status, Summary: "why", PreviewURL: "http://previews.example/pr-7"}
			if _, err := activityEnv(a).ExecuteActivity(a.RecordPreviewCheck, up); err != nil {
				t.Fatal(err)
			}
			check, err := a.Store.GetPreviewCheck(t.Context(), uuid.MustParse(started.CheckID))
			if err != nil || check.Status != tt.status || check.Summary != "why" || check.PreviewURL != "http://previews.example/pr-7" || check.FinishedAt == nil {
				t.Fatalf("check = %+v, %v", check, err)
			}
			run, err := a.Store.GetRun(t.Context(), uuid.MustParse(started.RunID))
			if err != nil || run.Status != tt.run || run.FinishedAt == nil {
				t.Fatalf("run = %+v, %v; want %s", run, err, tt.run)
			}
			// A retry reports what was recorded; a later outcome does not replace it.
			up.Status, up.Summary = domain.PreviewCheckCanceled, "later"
			if _, err := activityEnv(a).ExecuteActivity(a.RecordPreviewCheck, up); err != nil {
				t.Fatal(err)
			}
			if again, _ := a.Store.GetPreviewCheck(t.Context(), check.ID); again.Status != tt.status || again.Summary != "why" {
				t.Errorf("after a later outcome: %+v", again)
			}
		})
	}
}

// Waiting and running are not the end: the run goes on.
func TestRecordPreviewCheckWhileActive(t *testing.T) {
	a := &Activities{Store: storetest.New(t), Log: quietLog()}
	started := startOutsideCheck(t, a)
	for _, status := range []domain.PreviewCheckStatus{domain.PreviewCheckWaiting, domain.PreviewCheckRunning} {
		if _, err := activityEnv(a).ExecuteActivity(a.RecordPreviewCheck, PreviewCheckUpdate{CheckID: started.CheckID, Status: status, Summary: string(status)}); err != nil {
			t.Fatal(err)
		}
		check, _ := a.Store.GetPreviewCheck(t.Context(), uuid.MustParse(started.CheckID))
		run, _ := a.Store.GetRun(t.Context(), uuid.MustParse(started.RunID))
		if check.Status != status || check.FinishedAt != nil || run.Status != domain.ExecRunning {
			t.Errorf("%s: check %+v, run %s", status, check, run.Status)
		}
	}
	if _, err := activityEnv(a).ExecuteActivity(a.RecordPreviewCheck, PreviewCheckUpdate{CheckID: "not-an-id", Status: domain.PreviewCheckPassed}); err == nil {
		t.Error("a bad check id was accepted")
	}
}
