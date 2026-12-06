package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// PlanItem is one issue of a planner's breakdown (D178): a story, task or bug
// with a temporary ID that its siblings use to name it as a parent or blocker
// until the plan is approved and the issues exist on the git host.
type PlanItem struct {
	ID    string    `json:"id"`
	Type  IssueType `json:"type"`
	Title string    `json:"title"`
	Body  string    `json:"body"`
	// Parent is the temporary ID of the story the item sits under; empty puts
	// it directly under the planned epic.
	Parent string `json:"parent,omitempty"`
	// BlockedBy are the temporary IDs of the items this one waits for.
	BlockedBy []string `json:"blocked_by,omitempty"`
	// Flag is the feature flag the change ships behind (D159), written to the
	// issue as a `Flag: <key>` line; empty when the project has no flags, and
	// for a bug.
	Flag string `json:"flag,omitempty"`
	// Repository and Contract are the parts of a split sub-issue (D189, D198):
	// the project's repository its change is made in, and the contract between
	// its part and the other parts. A breakdown's items have neither.
	Repository string `json:"repository,omitempty"`
	Contract   string `json:"contract,omitempty"`
}

// IssueBreakdown is what the planner role returns: the `issue-breakdown`
// output contract, described by roles/schemas/issue-breakdown.json (D178).
type IssueBreakdown struct {
	// Summary tells the approver how the planner read the epic and what it assumed.
	Summary string     `json:"summary,omitempty"`
	Items   []PlanItem `json:"items"`
	// Edges order the sub-issues of a split (D198); a breakdown has none.
	Edges []PlanEdge `json:"edges,omitempty"`
}

// PlanState is where a plan proposal is in its life on the epic it plans.
type PlanState string

// Plan states. A proposal waits in the inbox as proposed; an approval holds it
// as approving while the issues are written; a rejected one keeps its feedback
// until the planner runs again, which replaces it.
const (
	PlanProposed  PlanState = "proposed"
	PlanApproving PlanState = "approving"
	PlanRejected  PlanState = "rejected"
)

// PlanWritten says which issue an item became once written.
type PlanWritten struct {
	ID      string    `json:"id"` // the item's temporary ID
	IssueID uuid.UUID `json:"issue_id"`
	Key     string    `json:"key"`
}

// PlanProposal is the planner's breakdown of an epic, kept on the epic while
// it waits for a person (D178): editable in the inbox, written to the git host
// on approval, or sent back with feedback.
type PlanProposal struct {
	// Kind is what the proposal is of: a breakdown of an epic when empty, or the
	// split of a story across repositories (D198).
	Kind    PlanKind   `json:"kind,omitempty"`
	State   PlanState  `json:"state"`
	Summary string     `json:"summary,omitempty"`
	Items   []PlanItem `json:"items"`
	// Edges are the split's dependencies, each with its mode (D198).
	Edges []PlanEdge `json:"edges,omitempty"`
	// RunID is the planning run, for its transcript.
	RunID string `json:"run_id,omitempty"`
	// EditedBy is who changed the proposal in the page before deciding on it;
	// Summary then describes a breakdown that is no longer exactly the planner's.
	EditedBy string `json:"edited_by,omitempty"`
	// Feedback is why a person sent the proposal back; set when rejected.
	Feedback string `json:"feedback,omitempty"`
	// ApprovedBy and ClaimedAt record the approval that is writing the issues;
	// a claim older than ApprovalLease may be taken over by a retry.
	ApprovedBy string     `json:"approved_by,omitempty"`
	ClaimedAt  *time.Time `json:"claimed_at,omitempty"`
	// Written are the items already written to the git host, in the order they
	// were written: an approval that stopped half way continues after them.
	Written []PlanWritten `json:"written,omitempty"`
	// WriteError is why the last approval stopped; empty before the first try.
	WriteError string `json:"write_error,omitempty"`
}

// ApprovalLease is how long a claimed approval keeps other approvals out. It
// outlasts the 4-minute write budget of an approval (D178), so a retry never
// overlaps a live one.
const ApprovalLease = 5 * time.Minute

// Limits keep a breakdown reviewable and small enough to store.
const (
	MaxPlanItems     = 60
	MaxPlanItemTitle = 256
	MaxPlanItemBody  = 20000
	MaxPlanSummary   = 4000
	maxPlanBlockers  = 20
)

var planItemIDRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)

// ParseIssueBreakdown decodes and validates a planner's result strictly:
// unknown fields, trailing data and anything outside the contract are rejected.
func ParseIssueBreakdown(raw []byte) (IssueBreakdown, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var b IssueBreakdown
	if err := dec.Decode(&b); err != nil {
		return IssueBreakdown{}, fmt.Errorf("issue breakdown: %w", err)
	}
	if dec.More() {
		return IssueBreakdown{}, errors.New("issue breakdown: trailing data after the JSON object")
	}
	if len(b.Edges) > 0 || slices.ContainsFunc(b.Items, func(it PlanItem) bool { return it.Repository != "" || it.Contract != "" }) {
		return IssueBreakdown{}, errors.New("issue breakdown: repositories, contracts and edges belong to the split of a story, not to a breakdown")
	}
	if err := ValidatePlanItems(b.Items); err != nil {
		return IssueBreakdown{}, err
	}
	if len(b.Summary) > MaxPlanSummary {
		return IssueBreakdown{}, fmt.Errorf("issue breakdown: summary is longer than %d bytes", MaxPlanSummary)
	}
	return b, nil
}

// ValidatePlanItems checks a breakdown, as the planner returns it and as a
// person edits it: IDs are unique, every parent and blocker is an item, the
// hierarchy fits (D57), and nothing waits for itself.
func ValidatePlanItems(items []PlanItem) error {
	var errs []error
	errf := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if len(items) == 0 {
		return errors.New("issue breakdown: it needs at least one item")
	}
	if len(items) > MaxPlanItems {
		return fmt.Errorf("issue breakdown: %d items, at most %d", len(items), MaxPlanItems)
	}
	byID := make(map[string]PlanItem, len(items))
	for i, it := range items {
		switch {
		case !planItemIDRE.MatchString(it.ID):
			errf("items[%d]: id %q must be lowercase letters, digits, dashes and underscores, starting with a letter, at most 24 characters", i, it.ID)
		case hasItem(byID, it.ID):
			errf("items[%d]: id %q is used twice", i, it.ID)
		}
		byID[it.ID] = it
	}
	for i, it := range items {
		at := func(format string, args ...any) { errf("items[%d] (%s): "+format, append([]any{i, it.ID}, args...)...) }
		switch it.Type {
		case IssueGeneric, IssueStory, IssueTask, IssueBug:
		default:
			at("type %q must be issue, story, task or bug", it.Type)
		}
		title := strings.TrimSpace(it.Title)
		switch {
		case title == "":
			at("the title is required")
		case utf8.RuneCountInString(title) > MaxPlanItemTitle:
			at("the title is longer than %d characters", MaxPlanItemTitle)
		}
		if len(it.Body) > MaxPlanItemBody {
			at("the body is longer than %d bytes", MaxPlanItemBody)
		}
		if it.Parent != "" {
			p, ok := byID[it.Parent]
			switch {
			case !ok:
				at("parent %q is not an item", it.Parent)
			case it.Parent == it.ID:
				at("an item cannot be its own parent")
			case !ValidParent(it.Type, p.Type):
				at("a %s cannot sit under a %s (%s)", it.Type, p.Type, p.ID)
			}
		}
		if len(it.BlockedBy) > maxPlanBlockers {
			at("blocked by at most %d items", maxPlanBlockers)
		}
		for j, b := range it.BlockedBy {
			switch {
			case !hasItem(byID, b):
				at("blocker %q is not an item", b)
			case b == it.ID:
				at("an item cannot block itself")
			case slices.Contains(it.BlockedBy[:j], b):
				at("blocker %q is listed twice", b)
			}
		}
		switch {
		case it.Flag != "" && !ValidFlagKey(it.Flag):
			at("flag %q is not a flag key (lowercase letters, digits and dashes, at most 63 characters)", it.Flag)
		case it.Flag != "" && it.Type == IssueBug:
			at("a bug has no flag")
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("issue breakdown: %w", err)
	}
	if _, err := OrderPlanItems(items); err != nil {
		return fmt.Errorf("issue breakdown: %w", err)
	}
	return nil
}

func hasItem(m map[string]PlanItem, id string) bool {
	_, ok := m[id]
	return ok
}

// OrderPlanItems puts the items in the order they can be written: every item
// after its parent and after the items that block it, otherwise as listed. It
// fails when an item would wait for itself, counting the hierarchy like
// CheckIssueGraph does: a parent is finished only once its children are, and a
// child waits for its ancestors' blockers.
func OrderPlanItems(items []PlanItem) ([]PlanItem, error) {
	epic := uuid.New()
	ids := make(map[string]uuid.UUID, len(items))
	nodes := []IssueNode{{ID: epic, Type: IssueEpic}}
	for _, it := range items {
		ids[it.ID] = uuid.New()
	}
	var deps []Dependency
	for _, it := range items {
		n := IssueNode{ID: ids[it.ID], Type: it.Type, Key: it.ID, ParentID: &epic}
		if p, ok := ids[it.Parent]; ok && it.Parent != "" {
			n.ParentID = &p
		}
		nodes = append(nodes, n)
		for _, b := range it.BlockedBy {
			if bid, ok := ids[b]; ok {
				deps = append(deps, Dependency{IssueID: ids[it.ID], DependsOnID: bid})
			}
		}
	}
	nodes[0].Key = "the epic"
	if err := CheckIssueGraph(nodes, deps); err != nil {
		return nil, err
	}
	// Repeatedly take the first item whose parent and blockers are written.
	written := make(map[string]bool, len(items))
	out := make([]PlanItem, 0, len(items))
	for len(out) < len(items) {
		progressed := false
		for _, it := range items {
			if written[it.ID] || (it.Parent != "" && !written[it.Parent]) {
				continue
			}
			if slices.ContainsFunc(it.BlockedBy, func(b string) bool { return !written[b] }) {
				continue
			}
			written[it.ID] = true
			out = append(out, it)
			progressed = true
			break
		}
		if !progressed {
			return nil, errors.New("the items wait for each other")
		}
	}
	return out, nil
}

// Validate checks a proposal as a person left it.
func (p PlanProposal) Validate() error {
	if len(p.Summary) > MaxPlanSummary {
		return fmt.Errorf("issue breakdown: summary is longer than %d bytes", MaxPlanSummary)
	}
	return ValidatePlanItems(p.Items)
}

// WrittenKey is the key of the issue an item was written as, if it was.
func (p PlanProposal) WrittenKey(id string) (PlanWritten, bool) {
	for _, w := range p.Written {
		if w.ID == id {
			return w, true
		}
	}
	return PlanWritten{}, false
}
