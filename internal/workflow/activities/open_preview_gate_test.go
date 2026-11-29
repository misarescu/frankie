package activities

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/store/storetest"
)

// D151, D158: with previewChecks: human, the check's gate is a step of its
// run, in the approvals inbox under its change request, and its decision goes
// to the check's workflow; the check waits meanwhile.
func TestOpenPreviewGate(t *testing.T) {
	a := &Activities{Store: storetest.New(t), Log: quietLog()}
	started := startOutsideCheck(t, a)
	req := PreviewGateRequest{CheckID: started.CheckID, RunID: started.RunID, Repo: "misarescu/Goodreads-Clone", Number: 7, URL: outsideCR,
		HeadSHA: outsideHead, ExpiresAt: time.Now().Add(time.Hour)}
	open := func() string {
		t.Helper()
		v, err := activityEnv(a).ExecuteActivity(a.OpenPreviewGate, req)
		var id string
		if err != nil || v.Get(&id) != nil {
			t.Fatalf("OpenPreviewGate: %v", err)
		}
		return id
	}
	id := open()
	if again := open(); again != id {
		t.Errorf("retry opened %s, want %s", again, id)
	}

	pending, err := a.Store.ListPendingApprovals(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	p := pending[0]
	run, _ := a.Store.GetRun(t.Context(), uuid.MustParse(started.RunID))
	if p.StepRunID.String() != id || p.StepID != "approve" || p.IssueKey != "preview-7" || p.IssueTitle != "misarescu/Goodreads-Clone#7 Add shelves" ||
		p.CommitSHA != outsideHead || p.ChangeRequestURL != outsideCR || p.TemporalWorkflowID != run.TemporalWorkflowID || p.TemporalRunID != run.TemporalRunID ||
		!strings.Contains(p.Reason, "frankie/preview") {
		t.Errorf("pending approval = %+v", p)
	}
	if p.CanRequestChanges {
		t.Error("a preview check offers sending changes back to a coder")
	}
	check, err := a.Store.GetPreviewCheck(t.Context(), uuid.MustParse(started.CheckID))
	if err != nil || check.Status != domain.PreviewCheckWaiting {
		t.Errorf("check = %+v, %v; want waiting", check, err)
	}

	if _, err := activityEnv(a).ExecuteActivity(a.CloseHumanGate, HumanGateClose{StepRunID: id, Status: domain.ApprovalApproved, By: "mihai"}); err != nil {
		t.Fatalf("CloseHumanGate: %v", err)
	}
	if pending, _ := a.Store.ListPendingApprovals(t.Context()); len(pending) != 0 {
		t.Errorf("pending after the decision = %+v", pending)
	}
	if _, err := activityEnv(a).ExecuteActivity(a.OpenPreviewGate, PreviewGateRequest{CheckID: "x", RunID: started.RunID}); err == nil {
		t.Error("a bad check id was accepted")
	}
}
