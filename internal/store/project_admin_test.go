package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
)

func countWhere(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// D183: the rename records who did it, keeps the key prefix, refuses a name
// another project has and an empty one, and a repeated name records nothing.
func TestRenameProject(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, other := mustProject(t, s), mustProject(t, s)

	got, err := s.RenameProject(ctx, p.ID, "  Goodreads  ", "mihai")
	if err != nil || got.Name != "Goodreads" || got.KeyPrefix != p.KeyPrefix {
		t.Fatalf("rename = %+v, %v; want the trimmed name and the same key prefix", got, err)
	}
	if _, err := s.RenameProject(ctx, p.ID, "Goodreads", "mihai"); err != nil {
		t.Fatal(err)
	}
	changes, err := s.ListProjectSettingChanges(ctx, p.ID)
	if err != nil || len(changes) != 1 || changes[0].Setting != SettingProjectName || changes[0].OldValue != p.Name || changes[0].NewValue != "Goodreads" || changes[0].ChangedBy != "mihai" {
		t.Fatalf("changes = %+v, %v; want one name change by mihai", changes, err)
	}
	if _, err := s.RenameProject(ctx, other.ID, "Goodreads", "mihai"); !errors.Is(err, ErrConflict) {
		t.Errorf("a name another project has: err = %v, want ErrConflict", err)
	}
	for _, name := range []string{"", "   ", string(make([]rune, MaxProjectNameLen+1))} {
		if _, err := s.RenameProject(ctx, p.ID, name, "mihai"); !errors.Is(err, ErrBadProjectName) {
			t.Errorf("name %q: err = %v, want ErrBadProjectName", name, err)
		}
	}
	if _, err := s.RenameProject(ctx, uuid.New(), "Nope", "mihai"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: err = %v, want ErrNotFound", err)
	}
}

// D183: the overview counts a project's issues by status and its overrides.
func TestListProjectOverviews(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	mustIssue(t, s, p.ID, domain.IssueDraft)
	mustIssue(t, s, p.ID, domain.IssueDraft)
	mustIssue(t, s, p.ID, domain.IssueMerged)
	mustIssue(t, s, p.ID, domain.IssueCanceled)
	if err := s.SetProjectMemberRole(t.Context(), p.ID, memberTestUser(t, s, "ana").ID, domain.PresetViewer, "root"); err != nil {
		t.Fatal(err)
	}
	empty := mustProject(t, s)

	got, err := s.ListProjectOverviews(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o := got[p.ID]
	if o.Total() != 4 || o.Open() != 2 || o.IssuesByStatus[domain.IssueDraft] != 2 || o.MemberOverrides != 1 {
		t.Errorf("overview = %+v (total %d, open %d), want 4 issues, 2 open, 1 override", o, o.Total(), o.Open())
	}
	if e := got[empty.ID]; e.Total() != 0 || e.Open() != 0 {
		t.Errorf("a project with no issues = %+v", e)
	}
}

// D183: each kind of work in progress refuses the delete, saying what; the
// project and everything of it stays.
func TestDeleteProjectRefusedWhileBusy(t *testing.T) {
	ctx := t.Context()
	cases := map[string]struct {
		setup func(t *testing.T, s *Store, p domain.Project)
		want  ProjectBlockers
	}{
		"an issue not yet closed": {
			setup: func(t *testing.T, s *Store, p domain.Project) { mustIssue(t, s, p.ID, domain.IssueReady) },
			want:  ProjectBlockers{OpenIssues: 1},
		},
		"a run in progress of a closed issue": {
			setup: func(t *testing.T, s *Store, p domain.Project) {
				mustRun(t, s, mustIssue(t, s, p.ID, domain.IssueFailed).ID)
			},
			want: ProjectBlockers{ActiveRuns: 1},
		},
		"an open change request": {
			setup: func(t *testing.T, s *Store, p domain.Project) {
				is := mustIssue(t, s, p.ID, domain.IssueCanceled)
				r := mustRun(t, s, is.ID)
				if _, err := s.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecCanceled); err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpsertChangeRequest(t.Context(), NewChangeRequest{IssueID: is.ID, RunID: r.ID, Repo: "acme/app", Number: 1,
					ProviderRef: "https://github.com/acme/app/pull/1", Branch: "agent/p-1/x", HeadSHA: "aaa"}); err != nil {
					t.Fatal(err)
				}
			},
			want: ProjectBlockers{OpenChangeRequests: 1},
		},
		"a release in progress": {
			setup: func(t *testing.T, s *Store, p domain.Project) { mustRelease(t, s, p.ID, "abc123") },
			want:  ProjectBlockers{ActiveReleases: 1},
		},
		"a change set being merged": {
			setup: func(t *testing.T, s *Store, p domain.Project) {
				is := mustIssue(t, s, p.ID, domain.IssueMerged)
				r := mustRun(t, s, is.ID)
				if _, err := s.TransitionRun(t.Context(), r.ID, domain.ExecPending, domain.ExecCanceled); err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpsertChangeSet(t.Context(), NewChangeSet{ID: uuid.New(), ProjectID: p.ID, IssueID: is.ID, RunID: r.ID}); err != nil {
					t.Fatal(err)
				}
			},
			want: ProjectBlockers{ActiveChangeSets: 1},
		},
		"a flag rollout running": {
			setup: func(t *testing.T, s *Store, p domain.Project) {
				is := mustIssue(t, s, p.ID, domain.IssueMerged)
				f, err := s.UpsertFlag(t.Context(), NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: is.ID})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.pool.Exec(t.Context(), `INSERT INTO runs (id, flag_id, workflow_snapshot, workflow_version, temporal_workflow_id, status)
					VALUES ($1, $2, '{}', '1', $3, 'running')`, domain.NewID(), f.ID, "wf-"+uuid.NewString()); err != nil {
					t.Fatal(err)
				}
			},
			want: ProjectBlockers{ActiveRuns: 1},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			p := mustProject(t, s)
			c.setup(t, s, p)

			err := s.DeleteProject(ctx, p.ID)
			var busy *ProjectBusyError
			if !errors.Is(err, ErrProjectBusy) || !errors.As(err, &busy) || busy.Blockers != c.want {
				t.Fatalf("delete: err = %v, want ErrProjectBusy with %+v", err, c.want)
			}
			if len(busy.Blockers.Reasons()) == 0 {
				t.Error("no reason given")
			}
			if _, err := s.GetProject(ctx, p.ID); err != nil {
				t.Errorf("the refused project is gone: %v", err)
			}
		})
	}
}

// D183: a project whose work ended is deleted with its history, its
// repositories stay registered and unlinked, and another project is untouched.
func TestDeleteProjectPurgesHistory(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	fx := newTwoRepoProject(t, s)
	p := fx.project
	if _, err := s.LinkRepositoryToProject(ctx, p.ID, fx.web, "root"); err != nil {
		t.Fatal(err)
	}
	other := mustProject(t, s)
	keep := mustIssue(t, s, other.ID, domain.IssueDraft)

	// History: a merged issue with its run, step run, event and change request,
	// a finished release with its issue and commits, a flag, a spec edit, a
	// dependency between the project's issues, a child issue of another project's
	// parent, an override and a rename.
	merged := mergedIssue(t, s, p.ID, "acme/app", 1, "m1")
	run, err := s.GetActiveRunForIssue(ctx, merged.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionRun(ctx, run.ID, domain.ExecPending, domain.ExecCanceled); err != nil {
		t.Fatal(err)
	}
	sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: run.ID, StepID: "code", Attempt: 1, Kind: domain.StepAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvent(ctx, NewEvent{RunID: &run.ID, StepRunID: &sr.ID, Type: domain.EventAssistantMessage}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO issue_dependencies (issue_id, depends_on_id) VALUES ($1, $2)`, keep.ID, merged.ID); err != nil {
		t.Fatal(err)
	}
	rel := mustRelease(t, s, p.ID, "abc123")
	mustTransitionRelease(t, s, rel.ID, domain.ReleasePending, domain.ReleaseInProgress, domain.ReleaseSucceeded)
	if _, err := s.UpsertFlag(ctx, NewFlag{ProjectID: p.ID, Key: "new-ui", IssueID: merged.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectMemberRole(ctx, p.ID, memberTestUser(t, s, "ana").ID, domain.PresetViewer, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameProject(ctx, p.ID, "Renamed", "root"); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteProject(ctx, p.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetProject(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the project is still there: %v", err)
	}
	for table, where := range map[string]string{
		"issues": "project_id", "releases": "project_id", "flags": "project_id", "project_members": "project_id",
		"project_setting_changes": "project_id", "project_repositories": "project_id", "change_sets": "project_id",
	} {
		if n := countWhere(t, s, "SELECT count(*) FROM "+table+" WHERE "+where+" = $1", p.ID); n != 0 {
			t.Errorf("%s still has %d rows of the project", table, n)
		}
	}
	for table, id := range map[string]uuid.UUID{"runs": run.ID, "step_runs": sr.ID, "release_issues": rel.ID} {
		col := "id"
		if table == "release_issues" {
			col = "release_id"
		}
		if n := countWhere(t, s, "SELECT count(*) FROM "+table+" WHERE "+col+" = $1", id); n != 0 {
			t.Errorf("%s still has %d rows of the project's history", table, n)
		}
	}
	if n := countWhere(t, s, "SELECT count(*) FROM change_requests WHERE issue_id = $1", merged.ID); n != 0 {
		t.Errorf("the change request stayed: %d", n)
	}
	if n := countWhere(t, s, "SELECT count(*) FROM events WHERE run_id = $1", run.ID); n != 0 {
		t.Errorf("the run's events stayed: %d", n)
	}
	if n := countWhere(t, s, "SELECT count(*) FROM issue_dependencies WHERE depends_on_id = $1", merged.ID); n != 0 {
		t.Errorf("a dependency on a deleted issue stayed: %d", n)
	}
	// The repositories stay registered, unlinked.
	for _, id := range []uuid.UUID{fx.primary, fx.web} {
		if n := countWhere(t, s, "SELECT count(*) FROM repositories WHERE id = $1", id); n != 1 {
			t.Errorf("repository %s was deleted", id)
		}
		if n := countWhere(t, s, "SELECT count(*) FROM project_repositories WHERE repository_id = $1", id); n != 0 {
			t.Errorf("repository %s is still linked", id)
		}
	}
	if _, err := s.GetIssue(ctx, keep.ID); err != nil {
		t.Errorf("another project's issue: %v", err)
	}
	if err := s.DeleteProject(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting it again: err = %v, want ErrNotFound", err)
	}
}

// D183: a project with no repository and no history is deleted at once.
func TestDeleteProjectWithoutRepositories(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	if err := s.DeleteProject(t.Context(), p.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
}
