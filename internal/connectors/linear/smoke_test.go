//go:build smoke

package linear

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// TestSmokeRealLinear checks the connector against a real workspace. It reads
// the team's issues and creates two issues titled "frankie probe ...", a
// parent and a child blocked by it, then cancels both. Run it with
//
//	FRANKIE_LINEAR_SMOKE_KEY=<personal API key> [FRANKIE_LINEAR_SMOKE_TEAM=FL] \
//	  mise exec -- go test -tags smoke -count=1 -v -run '^TestSmokeRealLinear$' ./internal/connectors/linear/
func TestSmokeRealLinear(t *testing.T) {
	key := os.Getenv("FRANKIE_LINEAR_SMOKE_KEY")
	if key == "" {
		t.Skip("FRANKIE_LINEAR_SMOKE_KEY is not set")
	}
	teamKey := os.Getenv("FRANKIE_LINEAR_SMOKE_TEAM")
	if teamKey == "" {
		teamKey = "FL"
	}
	ctx := t.Context()
	conn := tracker.Connection{Kind: tracker.KindLinear, Auth: "token", Token: strings.TrimSpace(key)}
	c := Connector{}

	who, err := c.Test(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(who)
	scopes, err := c.Scopes(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range scopes {
		found = found || s.Key == teamKey
	}
	if !found {
		t.Fatalf("team %s not among %v", teamKey, scopes)
	}
	tr, err := c.Tracker(conn, teamKey)
	if err != nil {
		t.Fatal(err)
	}

	open, err := tr.List(ctx, tracker.Query{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d open issues in %s", len(open), teamKey)
	for _, is := range open {
		if !is.Open || is.Scope != teamKey || is.Ref == "" || is.Key == "" {
			t.Errorf("odd issue %+v", is)
		}
	}
	if _, err := tr.List(ctx, tracker.Query{Filter: `{"priority":{"gte":0}}`}); err != nil {
		t.Errorf("filter: %v", err)
	}
	if _, err := tr.List(ctx, tracker.Query{Label: "bug"}); err != nil {
		t.Errorf("label: %v", err)
	}

	stamp := time.Now().Format("150405")
	parent, err := tr.CreateIssue(ctx, domain.NewExternalIssue{Title: "frankie probe parent " + stamp, Body: "Created by the Frankie connector's smoke test; canceled right after."})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.UpdateStatus(t.Context(), parent.Ref, domain.IssueCanceled) })
	child, err := tr.CreateIssue(ctx, domain.NewExternalIssue{
		Title: "frankie probe child " + stamp, Body: "child", ParentRef: parent.Ref, BlockedBy: []string{parent.Ref},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.UpdateStatus(t.Context(), child.Ref, domain.IssueCanceled) })
	t.Logf("created %s and %s", parent.Key, child.Key)

	got, err := tr.Get(ctx, child.Ref)
	if err != nil || got.Key != child.Key || got.OpenBlockers != 1 || !got.Open {
		t.Fatalf("Get child = %+v, %v", got, err)
	}
	if p, err := tr.Get(ctx, parent.Ref); err != nil || p.SubIssues != 1 {
		t.Fatalf("Get parent = %+v, %v", p, err)
	}
	if kids, err := tr.Children(ctx, parent); err != nil || len(kids) != 1 || kids[0].Ref != child.Ref {
		t.Fatalf("Children = %+v, %v", kids, err)
	}
	if bl, err := tr.BlockedBy(ctx, got); err != nil || len(bl) != 1 || bl[0].Ref != parent.Ref {
		t.Fatalf("BlockedBy = %+v, %v", bl, err)
	}
	if err := tr.Comment(ctx, child.Ref, "probe comment"); err != nil {
		t.Fatal(err)
	}
	upd, err := tr.UpdateIssueBody(ctx, child.Ref, "child, edited", got.UpdatedAt)
	if err != nil || upd.Body != "child, edited" {
		t.Fatalf("UpdateIssueBody = %+v, %v", upd, err)
	}
	if _, err := tr.UpdateIssueBody(ctx, child.Ref, "again", got.UpdatedAt); err == nil {
		t.Error("a stale body update was accepted")
	}
	for _, st := range []domain.IssueStatus{domain.IssueRunning, domain.IssueCanceled} {
		if err := tr.UpdateStatus(ctx, child.Ref, st); err != nil {
			t.Fatalf("UpdateStatus %s: %v", st, err)
		}
	}
	if after, err := tr.Get(ctx, child.Ref); err != nil || after.Open {
		t.Errorf("child after cancel = %+v, %v", after, err)
	}
}
