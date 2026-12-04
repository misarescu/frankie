package linear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// Tracker is one Linear team's issues.
type Tracker struct {
	c     *client
	scope string
	// names overrides the workflow state a status writes, by state name (D233 (3)).
	names map[domain.IssueStatus]string

	mu   sync.Mutex
	team *team
}

var _ tracker.Tracker = (*Tracker)(nil)

// Option configures a Tracker.
type Option func(*Tracker)

// WithStatusNames names the workflow state each Frankie status writes, in
// place of the first state of its type (tracker.statuses, D233 (3)).
func WithStatusNames(names map[domain.IssueStatus]string) Option {
	return func(t *Tracker) { t.names = names }
}

var _ tracker.StatusNamer = (*Tracker)(nil)

// WithStatusNames returns a tracker writing the named workflow states: names
// for running, merged (also written for released) and canceled, by state name
// (D233 (3)). A status without a name keeps the first state of its type.
func (t *Tracker) WithStatusNames(names map[domain.IssueStatus]string) tracker.Tracker {
	own := make(map[domain.IssueStatus]string, len(names)+1)
	for status, name := range names {
		own[status] = name
	}
	if name := own[domain.IssueMerged]; name != "" {
		own[domain.IssueReleased] = name
	}
	return &Tracker{c: t.c, scope: t.scope, names: own}
}

// team is a Linear team with its workflow states, read once per tracker.
type team struct {
	ID     string
	Key    string
	States []state
}

type state struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Position float64 `json:"position"`
}

func (*Tracker) Kind() tracker.Kind { return tracker.KindLinear }

// Scope is the team key.
func (t *Tracker) Scope() string { return t.scope }

// Capabilities: Linear keeps sub-issues, blocking relations, descriptions and
// its own numbers, and filters by IssueFilter.
func (*Tracker) Capabilities() tracker.Capabilities {
	return tracker.Capabilities{SubIssues: true, Blockers: true, BodyUpdate: true, OwnKeys: true, Filter: true}
}

// lookupTeam reads the team with key and its workflow states.
func lookupTeam(ctx context.Context, c *client, key string) (*team, error) {
	var data struct {
		Teams struct {
			Nodes []struct {
				ID     string `json:"id"`
				Key    string `json:"key"`
				States struct {
					Nodes []state `json:"nodes"`
				} `json:"states"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	const q = `query($key: String!) { teams(first: 1, filter: { key: { eq: $key } }) { nodes { id key states(first: 100) { nodes { id name type position } } } } }`
	if err := c.do(ctx, q, map[string]any{"key": key}, &data); err != nil {
		return nil, err
	}
	if len(data.Teams.Nodes) == 0 {
		return nil, fmt.Errorf("linear: no team with key %q", key)
	}
	n := data.Teams.Nodes[0]
	return &team{ID: n.ID, Key: n.Key, States: n.States.Nodes}, nil
}

// getTeam returns the tracker's team, read once.
func (t *Tracker) getTeam(ctx context.Context) (*team, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.team != nil {
		return t.team, nil
	}
	tm, err := lookupTeam(ctx, t.c, t.scope)
	if err != nil {
		return nil, err
	}
	t.team = tm
	return tm, nil
}

// List returns the team's open issues with q.Label, or matching q.Filter (a
// Linear IssueFilter as JSON).
func (t *Tracker) List(ctx context.Context, q tracker.Query) ([]domain.ExternalIssue, error) {
	filter := []any{
		map[string]any{"team": map[string]any{"key": map[string]any{"eq": t.scope}}},
		map[string]any{"state": map[string]any{"type": map[string]any{"nin": []string{"completed", "canceled"}}}},
	}
	switch {
	case strings.TrimSpace(q.Filter) != "":
		var user map[string]any
		if err := json.Unmarshal([]byte(q.Filter), &user); err != nil {
			return nil, fmt.Errorf("linear: the filter must be a JSON IssueFilter object: %w", err)
		}
		if user == nil {
			return nil, errors.New("linear: the filter must be a JSON IssueFilter object, not null")
		}
		filter = append(filter, user)
	case q.Label != "":
		filter = append(filter, map[string]any{"labels": map[string]any{"name": map[string]any{"eqIgnoreCase": q.Label}}})
	}
	const query = `query($filter: IssueFilter, $first: Int!, $after: String) {
  issues(filter: $filter, first: $first, after: $after) { nodes { ...IssueFields } pageInfo { hasNextPage endCursor } }
}` + issueFields
	var out []domain.ExternalIssue
	after := ""
	for range maxPages {
		vars := map[string]any{"filter": map[string]any{"and": filter}, "first": pageSize}
		if after != "" {
			vars["after"] = after
		}
		var data struct {
			Issues struct {
				Nodes    []issueNode `json:"nodes"`
				PageInfo pageInfo    `json:"pageInfo"`
			} `json:"issues"`
		}
		if err := t.c.do(ctx, query, vars, &data); err != nil {
			return nil, err
		}
		for _, n := range data.Issues.Nodes {
			out = append(out, n.external(t.scope))
		}
		if !data.Issues.PageInfo.HasNextPage || data.Issues.PageInfo.EndCursor == "" {
			break
		}
		after = data.Issues.PageInfo.EndCursor
	}
	return out, nil
}

// Children returns parent's sub-issues, open or closed.
func (t *Tracker) Children(ctx context.Context, parent domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	id, err := issueID(parent.Ref)
	if err != nil {
		return nil, err
	}
	const query = `query($id: String!, $first: Int!, $after: String) {
  issue(id: $id) { children(first: $first, after: $after) { nodes { ...IssueFields } pageInfo { hasNextPage endCursor } } }
}` + issueFields
	var out []domain.ExternalIssue
	after := ""
	for range maxPages {
		vars := map[string]any{"id": id, "first": pageSize}
		if after != "" {
			vars["after"] = after
		}
		var data struct {
			Issue struct {
				Children struct {
					Nodes    []issueNode `json:"nodes"`
					PageInfo pageInfo    `json:"pageInfo"`
				} `json:"children"`
			} `json:"issue"`
		}
		if err := t.c.do(ctx, query, vars, &data); err != nil {
			return nil, gone(parent.Ref, err)
		}
		for _, n := range data.Issue.Children.Nodes {
			out = append(out, n.external(t.scope))
		}
		if !data.Issue.Children.PageInfo.HasNextPage || data.Issue.Children.PageInfo.EndCursor == "" {
			break
		}
		after = data.Issue.Children.PageInfo.EndCursor
	}
	return out, nil
}

// BlockedBy returns the issues issue waits for, open or closed: the issues
// that have a "blocks" relation to it.
func (t *Tracker) BlockedBy(ctx context.Context, issue domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	id, err := issueID(issue.Ref)
	if err != nil {
		return nil, err
	}
	const query = `query($id: String!) {
  issue(id: $id) { inverseRelations(first: 100) { nodes { type issue { ...IssueFields } } } }
}` + issueFields
	var data struct {
		Issue struct {
			InverseRelations struct {
				Nodes []struct {
					Type  string    `json:"type"`
					Issue issueNode `json:"issue"`
				} `json:"nodes"`
			} `json:"inverseRelations"`
		} `json:"issue"`
	}
	if err := t.c.do(ctx, query, map[string]any{"id": id}, &data); err != nil {
		return nil, gone(issue.Ref, err)
	}
	var out []domain.ExternalIssue
	seen := map[string]bool{}
	for _, r := range data.Issue.InverseRelations.Nodes {
		if r.Type != "blocks" || seen[r.Issue.ID] {
			continue
		}
		seen[r.Issue.ID] = true
		out = append(out, r.Issue.external(t.scope))
	}
	return out, nil
}

// Get reads one issue.
func (t *Tracker) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	id, err := issueID(ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	const query = `query($id: String!) { issue(id: $id) { ...IssueFields } }` + issueFields
	var data struct {
		Issue *issueNode `json:"issue"`
	}
	if err := t.c.do(ctx, query, map[string]any{"id": id}, &data); err != nil {
		return domain.ExternalIssue{}, gone(ref, err)
	}
	if data.Issue == nil {
		return domain.ExternalIssue{}, fmt.Errorf("linear: issue %s: %w", ref, domain.ErrExternalIssueGone)
	}
	return data.Issue.external(t.scope), nil
}

// stateType is the workflow state type a status writes; "" writes nothing.
func stateType(s domain.IssueStatus) string {
	switch s {
	case domain.IssueRunning:
		return "started"
	case domain.IssueMerged, domain.IssueReleased:
		return "completed"
	case domain.IssueCanceled:
		return "canceled"
	}
	return ""
}

// pickState chooses the state a status writes: the one the project named, else
// the first (lowest position) of the status's type.
func (t *Tracker) pickState(tm *team, status domain.IssueStatus) (state, bool, error) {
	if name := t.names[status]; name != "" {
		for _, s := range tm.States {
			if strings.EqualFold(s.Name, name) {
				return s, true, nil
			}
		}
		return state{}, false, fmt.Errorf("linear: team %s has no workflow state named %q", tm.Key, name)
	}
	typ := stateType(status)
	if typ == "" {
		return state{}, false, nil
	}
	var best *state
	for i := range tm.States {
		s := &tm.States[i]
		if s.Type == typ && (best == nil || s.Position < best.Position) {
			best = s
		}
	}
	if best == nil {
		return state{}, false, fmt.Errorf("linear: team %s has no %s workflow state", tm.Key, typ)
	}
	return *best, true, nil
}

// UpdateStatus moves the issue into the workflow state its status maps to
// (D233 (3)); statuses that map to none change nothing.
func (t *Tracker) UpdateStatus(ctx context.Context, ref string, status domain.IssueStatus) error {
	if stateType(status) == "" && t.names[status] == "" {
		return nil
	}
	id, err := issueID(ref)
	if err != nil {
		return err
	}
	tm, err := t.getTeam(ctx)
	if err != nil {
		return err
	}
	st, ok, err := t.pickState(tm, status)
	if err != nil || !ok {
		return err
	}
	_, err = t.updateIssue(ctx, id, map[string]any{"stateId": st.ID})
	return gone(ref, err)
}

// updateIssue sends an issueUpdate and returns the issue after it.
func (t *Tracker) updateIssue(ctx context.Context, id string, input map[string]any) (issueNode, error) {
	const query = `mutation($id: String!, $input: IssueUpdateInput!) {
  issueUpdate(id: $id, input: $input) { success issue { ...IssueFields } }
}` + issueFields
	var data struct {
		IssueUpdate struct {
			Success bool       `json:"success"`
			Issue   *issueNode `json:"issue"`
		} `json:"issueUpdate"`
	}
	if err := t.c.do(ctx, query, map[string]any{"id": id, "input": input}, &data); err != nil {
		return issueNode{}, err
	}
	if !data.IssueUpdate.Success || data.IssueUpdate.Issue == nil {
		return issueNode{}, errors.New("linear: issueUpdate was not successful")
	}
	return *data.IssueUpdate.Issue, nil
}

// Comment adds a comment to the issue.
func (t *Tracker) Comment(ctx context.Context, ref, body string) error {
	id, err := issueID(ref)
	if err != nil {
		return err
	}
	const query = `mutation($input: CommentCreateInput!) { commentCreate(input: $input) { success } }`
	var data struct {
		CommentCreate struct{ Success bool } `json:"commentCreate"`
	}
	if err := t.c.do(ctx, query, map[string]any{"input": map[string]any{"issueId": id, "body": body}}, &data); err != nil {
		return gone(ref, err)
	}
	if !data.CommentCreate.Success {
		return errors.New("linear: commentCreate was not successful")
	}
	return nil
}

// CreateIssue opens an issue in the team with its labels (missing ones are
// created in the team), parent and blockers. Blockers are written after the
// issue exists, so a refused one leaves a *domain.PartialIssueError.
func (t *Tracker) CreateIssue(ctx context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if err := in.Validate(); err != nil {
		return domain.ExternalIssue{}, err
	}
	input := map[string]any{"title": in.Title}
	if in.Body != "" {
		input["description"] = in.Body
	}
	var blockers []string
	for _, ref := range in.BlockedBy {
		id, err := issueID(ref)
		if err != nil {
			return domain.ExternalIssue{}, err
		}
		blockers = append(blockers, id)
	}
	if in.ParentRef != "" {
		id, err := issueID(in.ParentRef)
		if err != nil {
			return domain.ExternalIssue{}, err
		}
		input["parentId"] = id
	}
	tm, err := t.getTeam(ctx)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	input["teamId"] = tm.ID
	if names := in.WithTypeLabel(); len(names) > 0 {
		ids, err := t.labelIDs(ctx, tm, names)
		if err != nil {
			return domain.ExternalIssue{}, err
		}
		input["labelIds"] = ids
	}

	const query = `mutation($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { ...IssueFields } } }` + issueFields
	var data struct {
		IssueCreate struct {
			Success bool       `json:"success"`
			Issue   *issueNode `json:"issue"`
		} `json:"issueCreate"`
	}
	if err := t.c.do(ctx, query, map[string]any{"input": input}, &data); err != nil {
		return domain.ExternalIssue{}, err
	}
	if !data.IssueCreate.Success || data.IssueCreate.Issue == nil {
		return domain.ExternalIssue{}, errors.New("linear: issueCreate was not successful")
	}
	created := data.IssueCreate.Issue.external(t.scope)

	var failed []error
	for i, blocker := range blockers {
		if err := t.relateBlocker(ctx, blocker, data.IssueCreate.Issue.ID); err != nil {
			failed = append(failed, fmt.Errorf("blocker %s: %w", in.BlockedBy[i], err))
		}
	}
	if len(failed) > 0 {
		return domain.ExternalIssue{}, &domain.PartialIssueError{Issue: created, Err: errors.Join(failed...)}
	}
	return created, nil
}

// relateBlocker records that blocker blocks issue.
func (t *Tracker) relateBlocker(ctx context.Context, blocker, issue string) error {
	const query = `mutation($input: IssueRelationCreateInput!) { issueRelationCreate(input: $input) { success } }`
	var data struct {
		IssueRelationCreate struct{ Success bool } `json:"issueRelationCreate"`
	}
	input := map[string]any{"issueId": blocker, "relatedIssueId": issue, "type": "blocks"}
	if err := t.c.do(ctx, query, map[string]any{"input": input}, &data); err != nil {
		return err
	}
	if !data.IssueRelationCreate.Success {
		return errors.New("issueRelationCreate was not successful")
	}
	return nil
}

// labelIDs resolves label names to ids in the team, matching a team or
// workspace label of that name (any case) and creating the team label when
// there is none.
func (t *Tracker) labelIDs(ctx context.Context, tm *team, names []string) ([]string, error) {
	const query = `query($team: ID!) {
  issueLabels(first: 250, filter: { or: [{ team: { id: { eq: $team } } }, { team: { null: true } }] }) { nodes { id name team { id } } }
}`
	var data struct {
		IssueLabels struct {
			Nodes []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Team *struct {
					ID string `json:"id"`
				} `json:"team"`
			} `json:"nodes"`
		} `json:"issueLabels"`
	}
	if err := t.c.do(ctx, query, map[string]any{"team": tm.ID}, &data); err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, l := range data.IssueLabels.Nodes {
		k := strings.ToLower(l.Name)
		if _, ok := byName[k]; ok && l.Team == nil {
			continue // keep the team's label over the workspace's
		}
		byName[k] = l.ID
	}
	var ids []string
	seen := map[string]bool{}
	for _, name := range names {
		k := strings.ToLower(strings.TrimSpace(name))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		id, ok := byName[k]
		if !ok {
			var err error
			if id, err = t.createLabel(ctx, tm, strings.TrimSpace(name)); err != nil {
				return nil, err
			}
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (t *Tracker) createLabel(ctx context.Context, tm *team, name string) (string, error) {
	const query = `mutation($input: IssueLabelCreateInput!) { issueLabelCreate(input: $input) { success issueLabel { id } } }`
	var data struct {
		IssueLabelCreate struct {
			Success    bool `json:"success"`
			IssueLabel *struct {
				ID string `json:"id"`
			} `json:"issueLabel"`
		} `json:"issueLabelCreate"`
	}
	input := map[string]any{"name": name, "teamId": tm.ID}
	if err := t.c.do(ctx, query, map[string]any{"input": input}, &data); err != nil {
		return "", fmt.Errorf("create label %q: %w", name, err)
	}
	if !data.IssueLabelCreate.Success || data.IssueLabelCreate.IssueLabel == nil {
		return "", fmt.Errorf("linear: issueLabelCreate %q was not successful", name)
	}
	return data.IssueLabelCreate.IssueLabel.ID, nil
}

// UpdateIssueBody replaces the issue's description when it is unchanged since
// ifUpdatedAt. Linear has no conditional update, so the check reads the issue
// first; a change between the read and the write is not caught.
func (t *Tracker) UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	current, err := t.Get(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	if !current.UpdatedAt.Equal(ifUpdatedAt) {
		return domain.ExternalIssue{}, &domain.IssueChangedError{Newer: current}
	}
	id, _ := issueID(ref)
	n, err := t.updateIssue(ctx, id, map[string]any{"description": body})
	if err != nil {
		return domain.ExternalIssue{}, gone(ref, err)
	}
	return n.external(t.scope), nil
}
