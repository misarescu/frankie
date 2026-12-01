package activities

import (
	"net/http"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func (f *queueFixture) settle(t *testing.T) SettleResult {
	t.Helper()
	v, err := activityEnv(f.a).ExecuteActivity(f.a.SettleMember, SettleRequest{Issue: f.in, ChangeRequestID: f.cr.ID.String(), Number: 9,
		HeadSHA: queuedHead, Method: domain.MergeSquash, Title: "gc-1: Add search (#9)"})
	if err != nil {
		t.Fatalf("SettleMember: %v", err)
	}
	var out SettleResult
	_ = v.Get(&out)
	return out
}

// M15 (D179): a member whose merge the queue did not report is settled from the
// provider: a merge that happened is recorded, with its commit, so the set can
// take it back out; one that did not is left alone and never merged by this.
func TestSettleMember(t *testing.T) {
	t.Run("a merge the queue did not report is recorded", func(t *testing.T) {
		f := newQueueActivityFixture(t)
		f.prov.pr = `{"state":"closed","merged":true,"merge_commit_sha":"m3rge","head":{"sha":"` + queuedHead + `"}}`
		f.prov.mergeAns = http.StatusMethodNotAllowed
		out := f.settle(t)
		if !out.Merged || out.MergeSHA != "m3rge" {
			t.Fatalf("settle = %+v", out)
		}
		cr, _ := f.a.Store.GetChangeRequest(t.Context(), f.cr.ID)
		if cr.Status != string(domain.ChangeRequestMerged) || cr.MergeSHA != "m3rge" {
			t.Errorf("change request = %s at %q", cr.Status, cr.MergeSHA)
		}
		if again := f.settle(t); !again.Merged || again.MergeSHA != "m3rge" {
			t.Errorf("settle again = %+v", again)
		}
	})
	t.Run("a merge of another commit has no known merge commit", func(t *testing.T) {
		f := newQueueActivityFixture(t)
		f.prov.pr = `{"state":"closed","merged":true,"merge_commit_sha":"m3rge","head":{"sha":"ffffffffffffffffffffffffffffffffffffffff"}}`
		f.prov.mergeAns = http.StatusMethodNotAllowed
		out := f.settle(t)
		if !out.Merged || out.MergeSHA != "" || out.Reason == "" {
			t.Fatalf("settle = %+v: merged, but its commit is not known", out)
		}
	})
	t.Run("an open change request is not merged", func(t *testing.T) {
		f := newQueueActivityFixture(t)
		out := f.settle(t)
		cr, _ := f.a.Store.GetChangeRequest(t.Context(), f.cr.ID)
		if out.Merged || len(f.prov.merged) != 0 || cr.Status != string(domain.ChangeRequestOpen) {
			t.Fatalf("settle = %+v, merge calls %v, change request %s", out, f.prov.merged, cr.Status)
		}
	})
}
