package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

// D159: a flag is recorded off, once per project and key, with the issue that
// named it.
func TestUpsertFlag(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	stage := json.RawMessage(`{"name":"rollout","driver":"flagd"}`)

	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID, Stage: stage})
	if err != nil {
		t.Fatal(err)
	}
	if f.State != domain.RolloutOff || f.Percentage != 0 || f.AtFullSince != nil || f.HeldReason != "" || f.IssueID != is.ID ||
		f.ReleaseID != nil || f.CleanupIssueID != nil || compactJSON(t, f.Stage) != string(stage) || f.Key != "new-ui" {
		t.Fatalf("UpsertFlag = %+v", f)
	}

	other := mustIssue(t, s, p.ID, domain.IssueMerged)
	again, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: other.ID})
	if err != nil || again.ID != f.ID || again.IssueID != is.ID {
		t.Fatalf("introducing the flag again = %+v, %v; want the first row unchanged", again, err)
	}
	got, err := s.GetFlag(ctx, p.ID, "new-ui")
	if err != nil || got.ID != f.ID {
		t.Fatalf("GetFlag = %+v, %v", got, err)
	}
	if _, err := s.GetFlag(ctx, p.ID, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetFlag of an unknown key = %v, want ErrNotFound", err)
	}

	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "New UI", IssueID: is.ID}); err == nil {
		t.Error("a flag whose key is not a flag key was accepted")
	}
	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "x", IssueID: uuid.Nil}); err == nil {
		t.Error("a flag without an issue was accepted")
	}

	// The same key in another project is another flag.
	p2 := mustProject(t, s)
	is2 := mustIssue(t, s, p2.ID, domain.IssueMerged)
	if f2, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p2.ID, Key: "new-ui", IssueID: is2.ID}); err != nil || f2.ID == f.ID {
		t.Fatalf("the key in another project = %+v, %v", f2, err)
	}
}

// compactJSON is raw without the whitespace Postgres' jsonb adds.
func compactJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// D159: the list is a project's own, newest first, with the issue's key.
func TestListProjectFlags(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	if rows, err := s.ListProjectFlags(ctx, p.ID); err != nil || len(rows) != 0 {
		t.Fatalf("a project without flags = %+v, %v", rows, err)
	}
	a, b := mustIssue(t, s, p.ID, domain.IssueMerged), mustIssue(t, s, p.ID, domain.IssueMerged)
	for _, in := range []NewFlag{{ProjectID: p.ID, Key: "first", IssueID: a.ID}, {ProjectID: p.ID, Key: "second", IssueID: b.ID}} {
		if _, err := s.UpsertFlag(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	p2 := mustProject(t, s)
	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p2.ID, Key: "elsewhere", IssueID: mustIssue(t, s, p2.ID, domain.IssueMerged).ID}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListProjectFlags(ctx, p.ID)
	if err != nil || len(rows) != 2 || rows[0].Key != "second" || rows[0].IssueKey != b.Key || rows[0].IssueTitle != b.Title || rows[1].Key != "first" {
		t.Fatalf("ListProjectFlags = %+v, %v", rows, err)
	}
}

// D159: the table keeps a percentage only in the percentage state, 1 to 99.
func TestFlagStateConstraint(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: mustIssue(t, s, p.ID, domain.IssueMerged).ID})
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]string{
		"percentage state without a percentage": `state = 'percentage'`,
		"a percentage of 100":                   `state = 'percentage', percentage = 100`,
		"a percentage in another state":         `state = 'internal', percentage = 25`,
		"an unknown state":                      `state = 'half'`,
	} {
		if _, err := s.pool.Exec(ctx, `UPDATE flags SET `+set+` WHERE id = $1`, f.ID); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE flags SET state = 'percentage', percentage = 25 WHERE id = $1`, f.ID); err != nil {
		t.Errorf("25 percent was refused: %v", err)
	}
}

// D159: a run belongs to exactly one subject, now one of four; a flag's run
// has only flag_id.
func TestRunSubjectCheckWithFlags(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueMerged)
	f, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID})
	if err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO runs (id, issue_id, flag_id, workflow_snapshot, workflow_version, temporal_workflow_id) VALUES ($1, $2, $3, '{}', '1', 'wf')`
	if _, err := s.pool.Exec(ctx, insert, domain.NewID(), nil, f.ID); err != nil {
		t.Errorf("a run of a flag alone was refused: %v", err)
	}
	if _, err := s.pool.Exec(ctx, insert, domain.NewID(), is.ID, f.ID); err == nil {
		t.Error("a run of an issue and a flag was accepted")
	}
	if _, err := s.pool.Exec(ctx, insert, domain.NewID(), nil, nil); err == nil {
		t.Error("a run without a subject was accepted")
	}
	// The previous binary inserts runs without flag_id.
	if _, err := s.pool.Exec(ctx, `INSERT INTO runs (id, issue_id, workflow_snapshot, workflow_version, temporal_workflow_id) VALUES ($1, $2, '{}', '1', 'wf2')`, domain.NewID(), is.ID); err != nil {
		t.Errorf("a run of an issue alone was refused: %v", err)
	}
}
