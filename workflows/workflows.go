// Package workflows holds the platform's built-in workflow definitions
// (docs/spec/03-workflows-and-gates.md). A project uses one by name, or adds its
// own in `.factory/workflows/` of its repo.
package workflows

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
)

//go:embed *.yaml
var files embed.FS

// Default is the definition a project runs when it names none.
const Default = "feature"

// Aliases are names workflows went by before they were renamed, to the name
// they have now (D269). A project config or a `workflow:` label naming the old
// one runs the new; a repo's own file under the old name still wins.
var Aliases = map[string]string{"default-build": "feature"}

// Canonical is the name a workflow is built in under: name itself unless it is
// an alias.
func Canonical(name string) string {
	if to, ok := Aliases[name]; ok {
		return to
	}
	return name
}

// LabelPrefix starts a label that picks the workflow an issue runs (D269):
// `workflow:refactor`.
const LabelPrefix = "workflow:"

// FromLabels is the workflow a `workflow:<name>` label names (case-insensitive),
// or "" when no label does. The name is not checked here: an unknown one fails
// the run when its definition is read.
func FromLabels(labels []string) string {
	for _, l := range labels {
		if len(l) > len(LabelPrefix) && strings.EqualFold(l[:len(LabelPrefix)], LabelPrefix) {
			return strings.ToLower(strings.TrimSpace(l[len(LabelPrefix):]))
		}
	}
	return ""
}

// defaultsByType are the built-in definitions issues of a type run when their
// project names none for it (D94).
var defaultsByType = map[string]string{"bug": "bug-fix"}

// DefaultFor is the built-in definition for issues of issueType, or Default.
func DefaultFor(issueType string) string {
	if name, ok := defaultsByType[issueType]; ok {
		return name
	}
	return Default
}

// byLabel are the built-in definitions an issue labelled so runs, whatever its
// type or its project names (D163). A repo's own `.factory/workflows/<name>.yaml`
// of the same name still replaces the built-in one.
var byLabel = []struct{ label, workflow string }{{domain.LabelFlagCleanup, "flag-cleanup"}, {domain.LabelConfigChange, "config-change"},
	{domain.LabelVerifyMap, "verify-map"}, {domain.LabelVerifyMaintain, "verify-maintain"}}

// ForLabels is the built-in definition an issue's labels select, or "" when
// none does.
func ForLabels(labels []string) string {
	for _, b := range byLabel {
		if slices.Contains(labels, b.label) {
			return b.workflow
		}
	}
	return ""
}

// ErrNotFound reports a name with no built-in definition.
var ErrNotFound = errors.New("no built-in workflow with that name")

// Names lists the built-in definitions, sorted.
func Names() []string {
	entries, _ := fs.ReadDir(files, ".")
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), path.Ext(e.Name())))
	}
	slices.Sort(names)
	return names
}

// Raw is the built-in definition called name as written, for the editor that
// starts a project's own copy from it (D169).
func Raw(name string) ([]byte, error) {
	name = Canonical(name)
	raw, err := files.ReadFile(name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("workflows: %q: %w", name, ErrNotFound)
	}
	return raw, nil
}

// Get parses and validates the built-in definition called name, or the one an
// alias names.
func Get(name string) (config.Workflow, error) {
	name = Canonical(name)
	raw, err := files.ReadFile(name + ".yaml")
	if err != nil {
		return config.Workflow{}, fmt.Errorf("workflows: %q: %w", name, ErrNotFound)
	}
	w, err := config.ParseWorkflow(raw)
	if err != nil {
		return config.Workflow{}, fmt.Errorf("workflows: built-in %q: %w", name, err)
	}
	if w.Name != name {
		return config.Workflow{}, fmt.Errorf("workflows: built-in file %s.yaml is named %q", name, w.Name)
	}
	return w, nil
}
