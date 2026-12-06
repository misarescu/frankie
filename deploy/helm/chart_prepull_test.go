package helm

import (
	"encoding/json"
	"strings"
	"testing"
)

// M21, D277: image pre-pull is off by default; on, it is a runc DaemonSet on the
// agent pool pulling the runner image and the listed ones, with a priority below
// sandboxes and no service account token.
func TestAgentPrePullChart_M21(t *testing.T) {
	has := func(objs []object, kind string) *object {
		for i := range objs {
			if objs[i].Kind == kind && strings.HasSuffix(objs[i].Name, "-prepull") {
				return &objs[i]
			}
		}
		return nil
	}
	if o := has(production(t), "DaemonSet"); o != nil {
		t.Fatalf("pre-pull rendered by default: %s", o.Name)
	}
	objs := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set", "agents.prePull.enabled=true",
		"--set", "agents.prePull.images[0]=ghcr.io/acme/tool:1",
		"--set", "agents.nodeSelector.pool=agents",
		"--set-json", `agents.tolerations=[{"key":"agents","operator":"Exists"}]`)
	ds := has(objs, "DaemonSet")
	if ds == nil {
		t.Fatal("no pre-pull DaemonSet")
	}
	raw, _ := json.Marshal(ds.Doc)
	s := string(raw)
	for _, want := range []string{
		"frankie-runner:sha-test", "ghcr.io/acme/tool:1", `"pool":"agents"`, `"key":"agents"`,
		`"automountServiceAccountToken":false`, `"priorityClassName":"frankie-prepull"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("DaemonSet lacks %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, "runtimeClassName") {
		t.Error("pre-pull must run on runc, not Kata")
	}
	pc := has(objs, "PriorityClass")
	if pc == nil || pc.Doc["value"].(float64) >= 0 {
		t.Errorf("PriorityClass = %v, want a negative value", pc)
	}
	for _, o := range objs {
		if strings.Contains(o.Name, "prepull") && (o.Kind == "Role" || o.Kind == "ClusterRole" || o.Kind == "RoleBinding") {
			t.Errorf("pre-pull renders RBAC %s %s", o.Kind, o.Name)
		}
	}
	// A preview cannot create a PriorityClass (D138): none is rendered.
	if has(preview(t, "--set", "agents.prePull.enabled=true"), "PriorityClass") != nil {
		t.Error("preview renders a PriorityClass")
	}
}
