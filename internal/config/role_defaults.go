package config

import (
	"cmp"
	"slices"
	"strings"
)

// harness is the harness an agent step runs: the step's own, else its role's
// default, else the platform's (D169).
func (a Agent) harness(r Role) string {
	return cmp.Or(a.Harness, r.DefaultHarness, DefaultHarness)
}

// ApplyRoleDefaults returns w with every agent step's harness and budget made
// explicit: the step's own, else its role's default, else the platform's
// (harness claude-code, budget 0 meaning the deployment's). The snapshot of a
// run holds the result, so a later change to a role never reaches a run in
// flight (invariant 4, D169). roles is what ResolveRoles returned for w; a step
// whose role is missing there keeps what it has, and ResolveRoles reports it.
func ApplyRoleDefaults(w Workflow, roles map[string]Role) Workflow {
	out := w
	out.Steps = make([]Step, len(w.Steps))
	for i, s := range w.Steps {
		out.Steps[i] = applyStepDefaults(s, roles)
	}
	return out
}

func applyStepDefaults(s Step, roles map[string]Role) Step {
	if s.Agent != nil {
		r := roles[s.Agent.RoleName()]
		a := *s.Agent
		a.Harness = a.harness(r)
		s.Agent = &a
		if s.BudgetUSD == 0 {
			s.BudgetUSD = r.DefaultBudgetUSD
		}
	}
	if s.Parallel != nil {
		branches := make([]Step, len(s.Parallel))
		for i, b := range s.Parallel {
			branches[i] = applyStepDefaults(b, roles)
		}
		s.Parallel = branches
	}
	return s
}

// HarnessInfo describes a harness a definition may name.
type HarnessInfo struct {
	Name string `json:"name"`
	// Available is whether the runner supports it now.
	Available bool `json:"available"`
	// APIs are the gateway APIs the harness speaks, which decide the providers
	// whose models it can use (D48).
	APIs []API `json:"apis"`
	// Lacks are the role tools the harness cannot provide.
	Lacks []string `json:"lacks,omitempty"`
	// Default marks the harness a step and role that name none run on.
	Default bool `json:"default,omitempty"`
}

// Harnesses lists the harnesses a definition may name, sorted by name: what
// the UI offers instead of a list of its own (D169).
func Harnesses() []HarnessInfo {
	out := make([]HarnessInfo, 0, len(harnesses))
	for name, h := range harnesses {
		out = append(out, HarnessInfo{Name: name, Available: h.available, APIs: slices.Clone(h.apis),
			Lacks: slices.Clone(h.lacks), Default: name == DefaultHarness})
	}
	slices.SortFunc(out, func(a, b HarnessInfo) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// HarnessNames lists the harness names, sorted.
func HarnessNames() []string {
	hs := Harnesses()
	names := make([]string, len(hs))
	for i, h := range hs {
		names[i] = h.Name
	}
	return names
}

// ModelAPI is the API the provider of a model ref serves, and whether the
// provider is known (D48).
func ModelAPI(ref string) (API, bool) {
	provider, _, _ := strings.Cut(ref, "/")
	api, ok := providerAPIs[provider]
	return api, ok
}

// RoleTools lists the harness-neutral tool names a role may allow.
func RoleTools() []string { return slices.Clone(roleTools) }

// OutputContracts lists the contracts a role file may declare.
func OutputContracts() []string { return slices.Clone(outputContracts) }
