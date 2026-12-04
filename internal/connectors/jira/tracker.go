package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// issueFields are the fields every read asks for.
const issueFields = "summary,description,reporter,labels,issuetype,status,updated,project,subtasks,issuelinks,parent"

// refPrefix starts every Jira ref: "jira:<issue id>", stable when an issue
// moves between projects and its key changes (D230).
const refPrefix = "jira:"

// typeLabels are the issue type names that become labels (D214).
var typeLabels = map[string]bool{"epic": true, "story": true, "task": true, "bug": true, "sub-task": true}

// Tracker is one Jira project's issues, read and written over REST API v3.
type Tracker struct {
	c        *client
	project  string
	statuses map[string]string
}

var _ tracker.Tracker = (*Tracker)(nil)

// Kind is tracker.KindJira.
func (t *Tracker) Kind() tracker.Kind { return tracker.KindJira }

// Scope is the project key.
func (t *Tracker) Scope() string { return t.project }

// Capabilities: Jira keeps sub-issues, blockers, body updates, its own keys
// and JQL filters.
func (t *Tracker) Capabilities() tracker.Capabilities {
	return tracker.Capabilities{SubIssues: true, Blockers: true, BodyUpdate: true, OwnKeys: true, Filter: true}
}

// jiraIssue is the part of an issue's JSON the connector reads.
type jiraIssue struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Reporter    *struct {
			DisplayName string `json:"displayName"`
		} `json:"reporter"`
		Labels    []string `json:"labels"`
		IssueType struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			Subtask        bool   `json:"subtask"`
			HierarchyLevel int    `json:"hierarchyLevel"`
		} `json:"issuetype"`
		Status struct {
			Name           string `json:"name"`
			StatusCategory struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"status"`
		Updated string `json:"updated"`
		Project struct {
			Key string `json:"key"`
		} `json:"project"`
		Subtasks   []json.RawMessage `json:"subtasks"`
		IssueLinks []struct {
			Type struct {
				Name string `json:"name"`
			} `json:"type"`
			InwardIssue *struct {
				ID     string `json:"id"`
				Key    string `json:"key"`
				Fields struct {
					Status struct {
						StatusCategory struct {
							Key string `json:"key"`
						} `json:"statusCategory"`
					} `json:"status"`
				} `json:"fields"`
			} `json:"inwardIssue"`
		} `json:"issuelinks"`
	} `json:"fields"`
}

// parseUpdated reads Jira's timestamp ("2026-12-04T10:00:00.000+0100"); the
// zero time when unreadable.
func parseUpdated(s string) time.Time {
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", time.RFC3339Nano, "2006-01-02T15:04:05-0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// numberOf is the numeric part of a key: "FS-12" is 12.
func numberOf(key string) int {
	i := strings.LastIndexByte(key, '-')
	n, err := strconv.Atoi(key[i+1:])
	if err != nil {
		return 0
	}
	return n
}

// open reports whether a status category is not done.
func open(category string) bool { return category != "done" }

// toExternal maps an issue to the domain type. children is the number of its
// sub-issues, which the caller worked out.
func (t *Tracker) toExternal(j jiraIssue, children int) domain.ExternalIssue {
	f := j.Fields
	e := domain.ExternalIssue{
		Ref:        refPrefix + j.ID,
		Scope:      f.Project.Key,
		Number:     numberOf(j.Key),
		Key:        j.Key,
		Title:      f.Summary,
		Body:       ADFToMarkdown(f.Description),
		Labels:     append([]string(nil), f.Labels...),
		SourceType: f.IssueType.Name,
		Open:       open(f.Status.StatusCategory.Key),
		UpdatedAt:  parseUpdated(f.Updated),
		SubIssues:  children,
	}
	if e.Scope == "" {
		e.Scope = t.project
	}
	if t.c.site != "" {
		e.URL = t.c.site + "/browse/" + j.Key
	}
	if f.Reporter != nil {
		e.Author = f.Reporter.DisplayName
	}
	if name := strings.ToLower(f.IssueType.Name); typeLabels[name] && !hasLabel(e.Labels, name) {
		e.Labels = append(e.Labels, name)
	}
	for _, l := range f.IssueLinks {
		if l.Type.Name == "Blocks" && l.InwardIssue != nil && open(l.InwardIssue.Fields.Status.StatusCategory.Key) {
			e.OpenBlockers++
		}
	}
	return e
}

func hasLabel(labels []string, name string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, name) {
			return true
		}
	}
	return false
}

// childCount counts an issue's sub-issues. A standard issue (hierarchy level 0)
// has only sub-tasks, which come with it; an epic or anything above has
// children found with one count over `parent = key`.
func (t *Tracker) childCount(ctx context.Context, j jiraIssue) int {
	it := j.Fields.IssueType
	if it.Subtask {
		return 0
	}
	if it.HierarchyLevel <= 0 {
		return len(j.Fields.Subtasks)
	}
	n, err := t.countChildren(ctx, j.Key)
	if err != nil {
		// The count is a hint for intake; an unreadable one must not hide the issue.
		return len(j.Fields.Subtasks)
	}
	return n
}

func (t *Tracker) countChildren(ctx context.Context, key string) (int, error) {
	var out struct {
		Count int `json:"count"`
	}
	if err := t.c.do(ctx, "POST", "/rest/api/3/search/approximate-count", map[string]string{"jql": "parent = " + jqlString(key)}, &out); err != nil {
		return 0, err
	}
	return out.Count, nil
}

// jqlString quotes a JQL string literal.
func jqlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// search runs a JQL query and returns every page of its issues, using the
// current search endpoint (the legacy /search was removed from Jira Cloud).
func (t *Tracker) search(ctx context.Context, jql, fields string) ([]jiraIssue, error) {
	var all []jiraIssue
	token := ""
	seen := map[string]bool{}
	for page := 0; page < 200; page++ {
		body := map[string]any{"jql": jql, "fields": strings.Split(fields, ","), "maxResults": 100}
		if token != "" {
			body["nextPageToken"] = token
		}
		var out struct {
			Issues        []jiraIssue `json:"issues"`
			NextPageToken string      `json:"nextPageToken"`
			IsLast        *bool       `json:"isLast"`
		}
		if err := t.c.do(ctx, "POST", "/rest/api/3/search/jql", body, &out); err != nil {
			return nil, fmt.Errorf("jira: search %q: %w", jql, err)
		}
		all = append(all, out.Issues...)
		if out.NextPageToken == "" || (out.IsLast != nil && *out.IsLast) || seen[out.NextPageToken] {
			return all, nil
		}
		seen[out.NextPageToken] = true
		token = out.NextPageToken
	}
	return all, fmt.Errorf("jira: search %q: more than 200 pages", jql)
}

func (t *Tracker) externals(ctx context.Context, issues []jiraIssue) []domain.ExternalIssue {
	out := make([]domain.ExternalIssue, 0, len(issues))
	for _, j := range issues {
		out = append(out, t.toExternal(j, t.childCount(ctx, j)))
	}
	return out
}

// List returns the project's open issues: those with q.Label, or matching
// q.Filter (a JQL clause) when it is set, in which case the label is ignored.
func (t *Tracker) List(ctx context.Context, q tracker.Query) ([]domain.ExternalIssue, error) {
	jql := "project = " + jqlString(t.project) + " AND statusCategory != Done"
	switch {
	case strings.TrimSpace(q.Filter) != "":
		jql += " AND (" + q.Filter + ")"
	case q.Label != "":
		jql += " AND labels = " + jqlString(q.Label)
	}
	issues, err := t.search(ctx, jql, issueFields)
	if err != nil {
		return nil, err
	}
	return t.externals(ctx, issues), nil
}

// Children returns an issue's sub-tasks and the issues whose parent it is.
func (t *Tracker) Children(ctx context.Context, parent domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	key := parent.Key
	if key == "" {
		p, err := t.Get(ctx, parent.Ref)
		if err != nil {
			return nil, err
		}
		key = p.Key
	}
	issues, err := t.search(ctx, "parent = "+jqlString(key), issueFields)
	if err != nil {
		return nil, err
	}
	return t.externals(ctx, issues), nil
}

// BlockedBy returns the issues linked to issue with "is blocked by", open or
// closed.
func (t *Tracker) BlockedBy(ctx context.Context, issue domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	j, err := t.read(ctx, issue.Ref)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, l := range j.Fields.IssueLinks {
		if l.Type.Name == "Blocks" && l.InwardIssue != nil {
			keys = append(keys, jqlString(l.InwardIssue.Key))
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	issues, err := t.search(ctx, "key in ("+strings.Join(keys, ",")+")", issueFields)
	if err != nil {
		return nil, err
	}
	return t.externals(ctx, issues), nil
}

// idOf strips the "jira:" prefix of a ref.
func idOf(ref string) (string, error) {
	id, ok := strings.CutPrefix(ref, refPrefix)
	if !ok || id == "" || strings.ContainsAny(id, "/?# ") {
		return "", fmt.Errorf("jira: %q is not a Jira issue ref", ref)
	}
	return id, nil
}

// read gets one issue's JSON; a missing one is domain.ErrExternalIssueGone.
func (t *Tracker) read(ctx context.Context, ref string) (jiraIssue, error) {
	id, err := idOf(ref)
	if err != nil {
		return jiraIssue{}, err
	}
	var j jiraIssue
	if err := t.c.do(ctx, "GET", "/rest/api/3/issue/"+id+"?fields="+url.QueryEscape(issueFields), nil, &j); err != nil {
		if isStatus(err, 404, 410) {
			return jiraIssue{}, fmt.Errorf("jira: %s: %w", ref, domain.ErrExternalIssueGone)
		}
		return jiraIssue{}, err
	}
	return j, nil
}

// Get reads one issue by ref.
func (t *Tracker) Get(ctx context.Context, ref string) (domain.ExternalIssue, error) {
	j, err := t.read(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	return t.toExternal(j, t.childCount(ctx, j)), nil
}

// Comment adds a comment, written as Atlassian Document Format.
func (t *Tracker) Comment(ctx context.Context, ref, body string) error {
	id, err := idOf(ref)
	if err != nil {
		return err
	}
	if err := t.c.do(ctx, "POST", "/rest/api/3/issue/"+id+"/comment", map[string]any{"body": MarkdownToADF(body)}, nil); err != nil {
		return fmt.Errorf("jira: comment on %s: %w", ref, err)
	}
	return nil
}

// UpdateIssueBody replaces the description when the issue is unchanged since
// ifUpdatedAt (a zero time skips the check).
func (t *Tracker) UpdateIssueBody(ctx context.Context, ref, body string, ifUpdatedAt time.Time) (domain.ExternalIssue, error) {
	cur, err := t.Get(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	if !ifUpdatedAt.IsZero() && !cur.UpdatedAt.Truncate(time.Millisecond).Equal(ifUpdatedAt.Truncate(time.Millisecond)) {
		return domain.ExternalIssue{}, &domain.IssueChangedError{Newer: cur}
	}
	id, _ := idOf(ref)
	fields := map[string]any{"description": MarkdownToADF(body)}
	if strings.TrimSpace(body) == "" {
		fields["description"] = nil
	}
	if err := t.c.do(ctx, "PUT", "/rest/api/3/issue/"+id, map[string]any{"fields": fields}, nil); err != nil {
		return domain.ExternalIssue{}, fmt.Errorf("jira: update %s: %w", ref, err)
	}
	return t.Get(ctx, ref)
}

// projectType is an issue type of the project.
type projectType struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Subtask        bool   `json:"subtask"`
	HierarchyLevel int    `json:"hierarchyLevel"`
}

func (t *Tracker) issueTypes(ctx context.Context) ([]projectType, error) {
	var p struct {
		IssueTypes []projectType `json:"issueTypes"`
	}
	if err := t.c.do(ctx, "GET", "/rest/api/3/project/"+url.PathEscape(t.project), nil, &p); err != nil {
		return nil, fmt.Errorf("jira: project %s: %w", t.project, err)
	}
	return p.IssueTypes, nil
}

// pickType chooses the issue type for a new issue.
//
//   - bug is "Bug" and epic is "Epic" when the project has them.
//   - Anything else is "Task", else the first standard type.
//   - A parent that is a standard issue (hierarchy level 0) takes only
//     sub-tasks in a company-managed project, so a sub-task type is chosen;
//     a parent that is an epic takes a standard type.
//
// ok is false when the parent cannot have the issue as a child (no sub-task
// type, or the parent is itself a sub-task).
func pickType(types []projectType, want domain.IssueType, parent *jiraIssue) (chosen projectType, ok bool) {
	find := func(pred func(projectType) bool) (projectType, bool) {
		for _, pt := range types {
			if pred(pt) {
				return pt, true
			}
		}
		return projectType{}, false
	}
	named := func(name string) (projectType, bool) {
		return find(func(p projectType) bool { return !p.Subtask && strings.EqualFold(p.Name, name) })
	}
	standard := func() (projectType, bool) {
		if pt, ok := named("Task"); ok {
			return pt, true
		}
		return find(func(p projectType) bool { return !p.Subtask && p.HierarchyLevel == 0 })
	}
	if parent != nil {
		switch pit := parent.Fields.IssueType; {
		case pit.Subtask:
			return projectType{}, false
		case pit.HierarchyLevel <= 0:
			if pt, found := find(func(p projectType) bool { return p.Subtask }); found {
				return pt, true
			}
			return projectType{}, false
		}
	}
	switch want {
	case domain.IssueBug:
		if pt, found := named("Bug"); found {
			return pt, true
		}
	case domain.IssueEpic:
		if pt, found := named("Epic"); found {
			return pt, true
		}
	}
	if pt, found := standard(); found {
		return pt, true
	}
	if pt, found := find(func(p projectType) bool { return !p.Subtask }); found {
		return pt, true
	}
	return projectType{}, false
}

// jiraLabel makes a label Jira accepts: no spaces.
func jiraLabel(l string) string {
	return strings.Join(strings.Fields(l), "-")
}

// CreateIssue opens an issue in the project (see pickType for the type). A
// parent or blockers it could not keep, after the issue exists, are a
// *domain.PartialIssueError.
func (t *Tracker) CreateIssue(ctx context.Context, in domain.NewExternalIssue) (domain.ExternalIssue, error) {
	if err := in.Validate(); err != nil {
		return domain.ExternalIssue{}, err
	}
	types, err := t.issueTypes(ctx)
	if err != nil {
		return domain.ExternalIssue{}, err
	}
	var parent *jiraIssue
	if in.ParentRef != "" {
		p, err := t.read(ctx, in.ParentRef)
		if err != nil {
			return domain.ExternalIssue{}, fmt.Errorf("jira: parent: %w", err)
		}
		parent = &p
	}
	chosen, ok := pickType(types, in.Type, parent)
	var relErr error
	if !ok && parent != nil {
		// The parent cannot hold this issue: create it as a root and report it.
		relErr = fmt.Errorf("%w: Jira cannot make this issue a child of %s", domain.ErrIssueRelationUnsupported, parent.Key)
		chosen, ok = pickType(types, in.Type, nil)
		parent = nil
	}
	if !ok {
		return domain.ExternalIssue{}, fmt.Errorf("jira: project %s has no issue type to create an issue with", t.project)
	}
	labels := make([]string, 0, len(in.Labels)+1)
	for _, l := range in.Labels {
		if l = jiraLabel(l); l != "" && !hasLabel(labels, l) {
			labels = append(labels, l)
		}
	}
	if in.Type != "" && !hasLabel(labels, string(in.Type)) {
		labels = append(labels, string(in.Type))
	}
	fields := map[string]any{
		"project":   map[string]string{"key": t.project},
		"summary":   strings.TrimSpace(in.Title),
		"issuetype": map[string]string{"id": chosen.ID},
	}
	if len(labels) > 0 {
		fields["labels"] = labels
	}
	if strings.TrimSpace(in.Body) != "" {
		fields["description"] = MarkdownToADF(in.Body)
	}
	if parent != nil {
		fields["parent"] = map[string]string{"id": parent.ID}
	}
	var created struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	err = t.c.do(ctx, "POST", "/rest/api/3/issue", map[string]any{"fields": fields}, &created)
	if err != nil && parent != nil && isStatus(err, 400) {
		// The project refuses this parent (e.g. a team-managed hierarchy): the
		// issue is still worth having, without its parent.
		relErr = fmt.Errorf("%w: %w", domain.ErrIssueRelationUnsupported, err)
		delete(fields, "parent")
		err = t.c.do(ctx, "POST", "/rest/api/3/issue", map[string]any{"fields": fields}, &created)
	}
	if err != nil {
		return domain.ExternalIssue{}, fmt.Errorf("jira: create issue: %w", err)
	}
	ref := refPrefix + created.ID
	for _, b := range in.BlockedBy {
		bid, err := idOf(b)
		if err == nil {
			// Jira reads the link as "<inwardIssue> blocks <outwardIssue>": the
			// blocker goes in inwardIssue (checked live on FS, D236).
			err = t.c.do(ctx, "POST", "/rest/api/3/issueLink", map[string]any{
				"type":         map[string]string{"name": "Blocks"},
				"inwardIssue":  map[string]string{"id": bid},
				"outwardIssue": map[string]string{"id": created.ID},
			}, nil)
		}
		if err != nil {
			relErr = errors.Join(relErr, fmt.Errorf("jira: link blocker %s: %w", b, err))
		}
	}
	issue, err := t.Get(ctx, ref)
	if err != nil {
		return domain.ExternalIssue{}, fmt.Errorf("jira: read created issue %s: %w", created.Key, err)
	}
	if relErr != nil {
		return issue, &domain.PartialIssueError{Issue: issue, Err: relErr}
	}
	return issue, nil
}
