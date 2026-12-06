package controlplane

import (
	"testing"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// M21 (D276): planning starts as the Plan workflow with the project's size for
// the planner in its snapshot; a starter without a size source sets none.
func TestStartPlanTakesTheProjectsSizes_M21(t *testing.T) {
	in := activities.IssueRunInput{IssueKey: "gc-9", IssueID: uuid.NewString(), Repo: "acme/app", BaseBranch: "main", Type: "epic"}
	size := sizing.Size{CPURequest: "300m", CPULimit: "1", Memory: "1Gi"}
	podMax := sizing.Cap{CPU: resource.MustParse("2"), Memory: resource.MustParse("4Gi")}

	c := &fakeTemporal{}
	p := planStarter{c: c, files: repoFiles{files: map[string]string{}}, sizes: fakeRoleSizes{sizes: map[string]sizing.Size{"planner": size}}, podMax: podMax}
	if err := p.StartPlan(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	got, ok := c.arg.(workflow.PlanInput)
	if !ok || c.opts.ID != "plan-gc-9" {
		t.Fatalf("started %+v %+v", c.opts, c.arg)
	}
	if got.Snapshot.RoleSizes["planner"] != size {
		t.Errorf("planner size = %+v, want %+v", got.Snapshot.RoleSizes["planner"], size)
	}

	c = &fakeTemporal{}
	if err := (planStarter{c: c, files: repoFiles{files: map[string]string{}}}).StartPlan(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if sizes := c.arg.(workflow.PlanInput).Snapshot.RoleSizes; sizes != nil {
		t.Errorf("no size source: sizes = %+v", sizes)
	}
}
