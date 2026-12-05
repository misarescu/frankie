package activities

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/storetest"
)

const (
	outsideHead = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	outsideCR   = "https://github.com/misarescu/Goodreads-Clone/pull/7"
)

func outsideCheck() PreviewCheckInput {
	return PreviewCheckInput{Repo: "misarescu/Goodreads-Clone", Number: 7, ChangeRequestURL: outsideCR, Title: "Add shelves", Branch: "feature/shelves",
		BaseBranch: "main", HeadSHA: outsideHead, Mode: config.PreviewChecksAuto,
		Stage: config.Stage{Name: "preview", Driver: "flux-preview", Verify: config.StageVerify{Suite: config.SuiteE2E}, URL: "http://previews.example/pr-{changeRequest}"}}
}

func startOutsideCheck(t *testing.T, a *Activities) PreviewCheckStarted {
	t.Helper()
	v, err := activityEnv(a).ExecuteActivity(a.StartPreviewCheck, outsideCheck())
	if err != nil {
		t.Fatalf("StartPreviewCheck: %v", err)
	}
	var got PreviewCheckStarted
	if err := v.Get(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// D158: a preview check is recorded with a run whose subject it is, and the
// run starts; a retry gets the same check and run.
func TestStartPreviewCheck(t *testing.T) {
	a := &Activities{Store: storetest.New(t), Log: quietLog()}
	first := startOutsideCheck(t, a)
	if again := startOutsideCheck(t, a); again != first {
		t.Errorf("retry = %+v, want %+v", again, first)
	}

	checkID, runID := uuid.MustParse(first.CheckID), uuid.MustParse(first.RunID)
	check, err := a.Store.GetPreviewCheck(t.Context(), checkID)
	if err != nil || check.Status != domain.PreviewCheckRunning || check.Number != 7 || check.HeadSHA != outsideHead || check.Branch != "feature/shelves" ||
		check.TemporalWorkflowID == "" {
		t.Fatalf("check = %+v, %v", check, err)
	}
	run, err := a.Store.GetRun(t.Context(), runID)
	if err != nil || run.PreviewCheckID != checkID || run.IssueID != uuid.Nil || run.ReleaseID != uuid.Nil || run.Status != domain.ExecRunning ||
		run.TemporalWorkflowID != check.TemporalWorkflowID || run.TemporalRunID == "" || run.WorkflowVersion != "preview-check" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	// What the check ran with is kept on the run (invariant 4).
	var snap struct{ PreviewCheck PreviewCheckInput }
	if err := json.Unmarshal(run.WorkflowSnapshot, &snap); err != nil || snap.PreviewCheck.Stage.Name != "preview" || snap.PreviewCheck.HeadSHA != outsideHead {
		t.Errorf("snapshot = %s, %v", run.WorkflowSnapshot, err)
	}
	if runs, err := a.Store.ListPreviewCheckRuns(t.Context(), checkID); err != nil || len(runs) != 1 {
		t.Errorf("runs = %+v, %v", runs, err)
	}

	if _, err := activityEnv(a).ExecuteActivity(a.StartPreviewCheck, PreviewCheckInput{Repo: "o/r"}); err == nil {
		t.Error("an incomplete check was started")
	}
}

// The workflow ID names the head, so a newer head is another workflow; the
// activities see the check as an issue-less input naming its change request.
func TestPreviewCheckInput(t *testing.T) {
	in := outsideCheck()
	if id := PreviewCheckWorkflowID(in.Repo, in.Number, in.HeadSHA); id != "preview-check-misarescu-Goodreads-Clone-7-eeeeeeeeeeee" {
		t.Errorf("workflow ID = %q", id)
	}
	if PreviewCheckWorkflowID(in.Repo, 7, strings.Repeat("f", 40)) == PreviewCheckWorkflowID(in.Repo, 7, in.HeadSHA) {
		t.Error("two heads share a workflow")
	}
	is := in.Issue()
	if is.Repo != in.Repo || is.BaseBranch != "main" || is.IssueKey != "pr-7" || is.IssueID != "" {
		t.Errorf("issue input = %+v", is)
	}
}
