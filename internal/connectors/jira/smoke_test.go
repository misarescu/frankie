package jira

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// TestSmokeLive checks the connector against a real Jira Cloud site. It is
// opt-in and writes: it reads the project and creates two issues named "frankie
// probe ...", which it moves to a done status at the end.
//
//	FRANKIE_JIRA_SMOKE_SITE=https://<site>.atlassian.net
//	FRANKIE_JIRA_SMOKE_EMAIL=<account email>
//	FRANKIE_JIRA_SMOKE_TOKEN=<API token>
//	FRANKIE_JIRA_SMOKE_PROJECT=<project key, default FS>
func TestSmokeLive(t *testing.T) {
	site, email, token := os.Getenv("FRANKIE_JIRA_SMOKE_SITE"), os.Getenv("FRANKIE_JIRA_SMOKE_EMAIL"), os.Getenv("FRANKIE_JIRA_SMOKE_TOKEN")
	if site == "" || email == "" || token == "" {
		t.Skip("set FRANKIE_JIRA_SMOKE_SITE, _EMAIL and _TOKEN to run against a real Jira site")
	}
	project := os.Getenv("FRANKIE_JIRA_SMOKE_PROJECT")
	if project == "" {
		project = "FS"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn := tracker.Connection{Kind: tracker.KindJira, Auth: "token", BaseURL: site, Username: email, Token: token}
	c := New(Options{})

	who, err := c.Test(ctx, conn)
	if err != nil || !strings.HasPrefix(who, "Authenticated as ") {
		t.Fatalf("Test = %q, %v", who, err)
	}
	scopes, err := c.Scopes(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range scopes {
		found = found || s.Key == project
	}
	if !found {
		t.Fatalf("project %s is not among %v", project, scopes)
	}
	tr, err := c.Tracker(conn, project)
	if err != nil {
		t.Fatal(err)
	}
	open, err := tr.List(ctx, tracker.Query{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	t.Logf("%d open issues in %s", len(open), project)

	stamp := time.Now().UTC().Format("20060102T150405")
	a, err := tr.CreateIssue(ctx, domain.NewExternalIssue{Title: "frankie probe " + stamp, Body: "# Probe\n\nA **bold** claim with `code`.\n\n- one\n- two\n\n```\nmise run test\n```", Labels: []string{"frankie-probe"}})
	if err != nil {
		t.Fatalf("create a: %v", err)
	}
	probes := []string{a.Ref}
	defer func() {
		for _, ref := range probes {
			if err := tr.UpdateStatus(context.Background(), ref, domain.IssueCanceled); err != nil {
				t.Errorf("cleanup %s: %v", ref, err)
			}
		}
	}()
	t.Logf("created %s (%s, %s)", a.Key, a.SourceType, a.URL)
	if a.Body == "" || !strings.Contains(a.Body, "**bold**") || !a.Open || a.Number == 0 || a.Scope != project {
		t.Errorf("created issue = %+v", a)
	}

	b, err := tr.CreateIssue(ctx, domain.NewExternalIssue{Title: "frankie probe " + stamp + " child", ParentRef: a.Ref, BlockedBy: []string{a.Ref}, Labels: []string{"frankie-probe"}})
	var partial *domain.PartialIssueError
	switch {
	case errors.As(err, &partial):
		t.Logf("child created with a relation refused: %v", err)
		b = partial.Issue
		probes = append(probes, b.Ref)
	case err != nil:
		t.Fatalf("create b: %v", err)
	default:
		probes = append(probes, b.Ref)
	}
	t.Logf("created %s (%s) blockers=%d", b.Key, b.SourceType, b.OpenBlockers)

	// Jira's search index lags a write by a moment.
	var kids []domain.ExternalIssue
	for range 10 {
		if kids, err = tr.Children(ctx, a); err == nil && len(kids) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		t.Errorf("Children: %v", err)
	}
	t.Logf("children of %s: %d", a.Key, len(kids))

	gotB, err := tr.Get(ctx, b.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if gotB.OpenBlockers != 1 {
		t.Errorf("%s blocked by %s: OpenBlockers = %d (is the Blocks link the right way round?)", b.Key, a.Key, gotB.OpenBlockers)
	}
	blockers, err := tr.BlockedBy(ctx, gotB)
	if err != nil || len(blockers) != 1 || blockers[0].Ref != a.Ref {
		t.Errorf("BlockedBy = %+v, %v", blockers, err)
	}
	gotA, err := tr.Get(ctx, a.Ref)
	if err != nil || gotA.OpenBlockers != 0 {
		t.Errorf("%s should block, not be blocked: %+v, %v", a.Key, gotA, err)
	}

	if err := tr.Comment(ctx, a.Ref, "Comment from the **smoke test**."); err != nil {
		t.Errorf("Comment: %v", err)
	}
	if _, err := tr.UpdateIssueBody(ctx, a.Ref, "Changed behind your back", a.UpdatedAt.Add(-time.Hour)); !errors.Is(err, domain.ErrIssueChanged) {
		t.Errorf("a stale body update: %v", err)
	}
	if upd, err := tr.UpdateIssueBody(ctx, a.Ref, "# Updated\n\nBody _replaced_.", time.Time{}); err != nil || !strings.Contains(upd.Body, "# Updated") {
		t.Errorf("UpdateIssueBody = %+v, %v", upd, err)
	}

	if err := tr.UpdateStatus(ctx, a.Ref, domain.IssueRunning); err != nil {
		t.Errorf("running: %v", err)
	} else if g, err := tr.Get(ctx, a.Ref); err != nil || !g.Open {
		t.Errorf("after running: %+v, %v", g, err)
	}
	if err := tr.UpdateStatus(ctx, a.Ref, domain.IssueCanceled); err != nil {
		t.Errorf("canceled: %v", err)
	} else if g, err := tr.Get(ctx, a.Ref); err != nil || g.Open {
		t.Errorf("after cancel the issue should be done: %+v, %v", g, err)
	}
	if _, err := tr.Get(ctx, "jira:99999999"); !errors.Is(err, domain.ErrExternalIssueGone) {
		t.Errorf("a missing issue: %v", err)
	}
}
