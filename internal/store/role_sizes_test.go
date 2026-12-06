package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sizing"
)

// M21 D276: a project's role sizes are kept per role, a change is recorded
// with who made it, the same size again records nothing, and clearing a size
// that is not set is not found.
func TestRoleSizes_M21(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	other := mustProject(t, s)
	ctx := t.Context()
	small := sizing.Size{CPURequest: "250m", CPULimit: "1", Memory: "1Gi"}
	big := sizing.Size{CPURequest: "1", CPULimit: "2", Memory: "3Gi"}

	if err := s.SetRoleSize(ctx, p.ID, "coder", small, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRoleSize(ctx, p.ID, "coder", small, "bo"); err != nil { // no change
		t.Fatal(err)
	}
	if err := s.SetRoleSize(ctx, p.ID, "reviewer", big, "bo"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRoleSize(ctx, p.ID, "coder", big, "bo"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRoleSize(ctx, other.ID, "coder", small, "bo"); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListRoleSizes(ctx, p.ID)
	if err != nil || len(got) != 2 || got[0].Role != "coder" || got[0].Size != big || got[0].UpdatedBy != "bo" || got[1].Role != "reviewer" {
		t.Fatalf("sizes = %+v, %v", got, err)
	}

	if err := s.ClearRoleSize(ctx, p.ID, "coder", "ana"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearRoleSize(ctx, p.ID, "coder", "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("clearing a size that is not set = %v, want ErrNotFound", err)
	}
	if err := s.SetRoleSize(ctx, p.ID, "coder", small, " "); err == nil {
		t.Error("a change without an actor was accepted")
	}

	changes, err := s.ListProjectSettingChanges(ctx, p.ID)
	if err != nil || len(changes) != 4 {
		t.Fatalf("changes = %+v, %v; want four (the repeat is no change)", changes, err)
	}
	if c := changes[0]; c.Setting != "pod_size.coder" || c.OldValue != "cpu 1/2, memory 3Gi" || c.NewValue != "" || c.ChangedBy != "ana" {
		t.Errorf("newest change = %+v", c)
	}
	if c := changes[3]; c.OldValue != "" || c.NewValue != "cpu 250m/1, memory 1Gi" || c.ChangedBy != "ana" {
		t.Errorf("first change = %+v", c)
	}
}

// M21 D276: a run snapshots the sizes of the project its issue is in.
func TestRoleSizesForIssue_M21(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	other := mustProject(t, s)
	ctx := t.Context()
	size := sizing.Size{CPURequest: "250m", CPULimit: "1", Memory: "1Gi"}
	if err := s.SetRoleSize(ctx, p.ID, "coder", size, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRoleSize(ctx, other.ID, "reviewer", size, "ana"); err != nil {
		t.Fatal(err)
	}
	is := mustIssue(t, s, p.ID, domain.IssueReady)
	got, err := s.RoleSizesForIssue(ctx, is.ID)
	if err != nil || len(got) != 1 || got["coder"] != size {
		t.Fatalf("sizes for issue = %+v, %v", got, err)
	}
}

// M21 D276: usage samples are the last 30 finished agent steps of each role of
// the project, with every reading, inside the window.
func TestRoleUsage_M21(t *testing.T) {
	s := newTestStore(t)
	p := mustProject(t, s)
	ctx := t.Context()
	is := mustIssue(t, s, p.ID, domain.IssueRunning)
	r := mustRun(t, s, is.ID)
	finish := func(step string, role string, res *domain.StepResources) {
		t.Helper()
		sr, err := s.CreateStepRun(ctx, NewStepRun{RunID: r.ID, StepID: step, Attempt: 1, Kind: domain.StepAgent})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetStepRunStartup(ctx, sr.ID, StepStartupRecord{Role: role}); err != nil {
			t.Fatal(err)
		}
		if res != nil {
			if _, err := s.SetStepRunResources(ctx, sr.ID, *res); err != nil {
				t.Fatal(err)
			}
		}
		for _, tr := range [][2]domain.ExecStatus{{domain.ExecPending, domain.ExecRunning}, {domain.ExecRunning, domain.ExecSucceeded}} {
			if _, err := s.TransitionStepRun(ctx, sr.ID, tr[0], tr[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	full := domain.StepResources{PeakMemoryBytes: 1 << 30, CPUSeconds: 12, PeakCPUMillicores: 900}
	for i := range 32 {
		finish("coder-"+uuid.NewString()[:4]+string(rune('a'+i%20)), "coder", &full)
	}
	finish("review", "reviewer", &full)
	finish("partial", "reviewer", &domain.StepResources{CPUSeconds: 3}) // no memory reading
	finish("nodata", "reviewer", nil)

	got, err := s.RoleUsage(ctx, p.ID, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got["coder"]) != 30 || len(got["reviewer"]) != 1 {
		t.Fatalf("samples: coder %d (want 30), reviewer %d (want 1)", len(got["coder"]), len(got["reviewer"]))
	}
	if g := got["coder"][0]; g.PeakMemoryBytes != 1<<30 || g.CPUSeconds != 12 || g.PeakMillicores != 900 {
		t.Errorf("sample = %+v", g)
	}
	if later, err := s.RoleUsage(ctx, p.ID, time.Now().Add(time.Hour)); err != nil || len(later) != 0 {
		t.Errorf("samples after the window = %+v, %v", later, err)
	}
	if none, err := s.RoleUsage(ctx, mustProject(t, s).ID, time.Now().Add(-time.Hour)); err != nil || len(none) != 0 {
		t.Errorf("another project's samples = %+v, %v", none, err)
	}
}
