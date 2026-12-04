package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// DependencyMode is how an issue waits for the one it depends on (D198).
type DependencyMode string

// Dependency modes (D191, D199). Blocks is every dependency before D191: the
// dependent waits until the other is merged (D62). Together says the two are
// members of one change set (D179): neither waits for the other to start, and
// they merge as one once both are green. Released says the dependent waits
// until the other is merged and a release carrying it succeeded, and is then
// told which version to move to.
const (
	DependencyBlocks   DependencyMode = "blocks"
	DependencyTogether DependencyMode = "together"
	DependencyReleased DependencyMode = "released"
)

// Valid says whether m is one of the modes.
func (m DependencyMode) Valid() bool {
	return m == DependencyBlocks || m == DependencyTogether || m == DependencyReleased
}

// PlanKind is what a plan proposal is of (D198).
type PlanKind string

// Plan kinds. The zero value is the breakdown of an epic (D178), so every
// proposal stored before splits has this kind.
const (
	PlanBreakdown PlanKind = ""
	PlanSplit     PlanKind = "split"
)

// PlanEdge orders two sub-issues of a split: To waits for From, merging
// together with it or after its release (D191). Mode is never "blocks": a
// split's edges say which of the two it is.
type PlanEdge struct {
	From string         `json:"from"`
	To   string         `json:"to"`
	Mode DependencyMode `json:"mode"`
}

// MaxSplitEdges bounds a split's edges; with at most one sub-issue per
// repository it is far above what a project needs.
const MaxSplitEdges = 60

// ValidateSplit checks the split of a story as the planner returns it and as a
// person edits it (D198): at least two sub-issues, each a task directly under
// the story, in a repository the project links (linked, full names) and at
// most one per repository; edges between them that name sub-issues, say
// together or released, repeat none and close no cycle. The sub-issues take
// their order from the edges, not from blockers.
func ValidateSplit(items []PlanItem, edges []PlanEdge, linked []string) error {
	if err := ValidatePlanItems(items); err != nil {
		return err
	}
	var errs []error
	errf := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if len(items) < 2 {
		errf("a split needs at least two sub-issues, one per repository")
	}
	seen := map[string]string{}
	for i, it := range items {
		at := func(format string, args ...any) { errf("items[%d] (%s): "+format, append([]any{i, it.ID}, args...)...) }
		switch {
		case it.Type != IssueTask && it.Type != IssueGeneric:
			at("a sub-issue is a task or an issue, not a %s", it.Type)
		case it.Parent != "":
			at("a sub-issue sits directly under the story")
		case len(it.BlockedBy) > 0:
			at("sub-issues wait for each other through edges, not blockers")
		}
		repo := strings.TrimSpace(it.Repository)
		switch {
		case repo == "":
			at("the repository is required")
		case !slices.ContainsFunc(linked, func(l string) bool { return strings.EqualFold(l, repo) }):
			at("the repository %q is not linked to the project", repo)
		case seen[strings.ToLower(repo)] != "":
			at("the repository %q is already the one of %s: a split has one sub-issue per repository", repo, seen[strings.ToLower(repo)])
		}
		seen[strings.ToLower(repo)] = it.ID
		if len(it.Contract) > MaxPlanItemBody {
			at("the contract is longer than %d bytes", MaxPlanItemBody)
		}
	}
	if len(edges) > MaxSplitEdges {
		errf("%d edges, at most %d", len(edges), MaxSplitEdges)
	}
	ids := map[string]bool{}
	for _, it := range items {
		ids[it.ID] = true
	}
	pairs := map[[2]string]bool{}
	for i, e := range edges {
		at := func(format string, args ...any) {
			errf("edges[%d] (%s -> %s): "+format, append([]any{i, e.From, e.To}, args...)...)
		}
		switch {
		case !ids[e.From]:
			at("%q is not a sub-issue", e.From)
		case !ids[e.To]:
			at("%q is not a sub-issue", e.To)
		case e.From == e.To:
			at("a sub-issue cannot wait for itself")
		case e.Mode != DependencyTogether && e.Mode != DependencyReleased:
			at("the mode %q must be together or released", e.Mode)
		case pairs[[2]string{e.From, e.To}]:
			at("the same pair is listed twice")
		}
		pairs[[2]string{e.From, e.To}] = true
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("issue split: %w", err)
	}
	if _, err := OrderSplit(items, edges); err != nil {
		return fmt.Errorf("issue split: %w", err)
	}
	wait := make([]WaitEdge, len(edges))
	for i, e := range edges {
		wait[i] = WaitEdge{Waiter: e.To, Blocker: e.From, Mode: e.Mode}
	}
	if cycle := JointDeadlock(wait, ""); cycle != nil {
		return fmt.Errorf("issue split: %w", DeadlockError(cycle))
	}
	return nil
}

// OrderSplit puts a split's sub-issues in the order they can be written, each
// after the ones it waits for, with BlockedBy set from the edges.
func OrderSplit(items []PlanItem, edges []PlanEdge) ([]PlanItem, error) {
	withBlockers := make([]PlanItem, len(items))
	for i, it := range items {
		it.BlockedBy = nil
		for _, e := range edges {
			if e.To == it.ID && !slices.Contains(it.BlockedBy, e.From) {
				it.BlockedBy = append(it.BlockedBy, e.From)
			}
		}
		withBlockers[i] = it
	}
	return OrderPlanItems(withBlockers)
}

// EdgeMode is the mode of the edge that makes to wait for from, blocks when
// there is none.
func EdgeMode(edges []PlanEdge, from, to string) DependencyMode {
	for _, e := range edges {
		if e.From == from && e.To == to {
			return e.Mode
		}
	}
	return DependencyBlocks
}

// ParseIssueSplit decodes and validates the planner's split of a story: the
// `issue-breakdown` contract with a repository and a contract on each item and
// the edges between them (D198). linked are the project's repositories.
func ParseIssueSplit(raw []byte, linked []string) (IssueBreakdown, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var b IssueBreakdown
	if err := dec.Decode(&b); err != nil {
		return IssueBreakdown{}, fmt.Errorf("issue split: %w", err)
	}
	if dec.More() {
		return IssueBreakdown{}, errors.New("issue split: trailing data after the JSON object")
	}
	if len(b.Summary) > MaxPlanSummary {
		return IssueBreakdown{}, fmt.Errorf("issue split: summary is longer than %d bytes", MaxPlanSummary)
	}
	if err := ValidateSplit(b.Items, b.Edges, linked); err != nil {
		return IssueBreakdown{}, err
	}
	return b, nil
}

// SplitBody is the text a sub-issue is written with: its own text, then the
// contract between its part and the others.
func SplitBody(it PlanItem) string {
	contract := strings.TrimSpace(it.Contract)
	if contract == "" {
		return it.Body
	}
	section := "## Contract with the other parts\n\n" + contract + "\n"
	if strings.TrimSpace(it.Body) == "" {
		return section
	}
	return strings.TrimRight(it.Body, "\n") + "\n\n" + section
}

// NamedRepos are the repositories among linked (full names) that a text names,
// without regard to case, as `owner/name` standing on its own: a longer name
// that starts with it does not count. The order is that of linked.
func NamedRepos(text string, linked []string) []string {
	var out []string
	for _, name := range linked {
		re, err := regexp.Compile(`(?i)(^|[^\w./-])` + regexp.QuoteMeta(name) + `($|[^\w-])`)
		if err == nil && re.MatchString(text) && !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, name) }) {
			out = append(out, name)
		}
	}
	return out
}

// NeedsSplit says whether a story's text names several of the project's
// repositories without choosing one with a `Repo:` line, so its work spans
// them and a person should split it (D189, D198).
func NeedsSplit(text string, linked []string) bool {
	return ExtractRepo(text) == "" && len(NamedRepos(text, linked)) >= 2
}
