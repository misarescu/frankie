package linear

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// refPrefix starts a Linear issue's Ref: "linear:<issue uuid>", stable when
// the issue moves teams and its key changes (D230).
const refPrefix = "linear:"

// pageSize and maxPages bound a listing: pages stay inside Linear's query
// complexity limit with the nested fields below (labels, children and
// relations are read 25 at a time).
const (
	pageSize = 50
	maxPages = 200
)

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// issueFields is the fragment every issue read selects.
const issueFields = `
fragment IssueFields on Issue {
  id identifier number title description url updatedAt
  creator { name }
  team { key }
  labels(first: 25) { nodes { name } }
  state { type }
  children(first: 25) { nodes { id } }
  inverseRelations(first: 25) { nodes { type issue { id state { type } } } }
}`

// issueNode is an issue as issueFields selects it.
type issueNode struct {
	ID          string    `json:"id"`
	Identifier  string    `json:"identifier"`
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Description *string   `json:"description"`
	URL         string    `json:"url"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Creator     *struct {
		Name string `json:"name"`
	} `json:"creator"`
	Team *struct {
		Key string `json:"key"`
	} `json:"team"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	State struct {
		Type string `json:"type"`
	} `json:"state"`
	Children struct {
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	} `json:"children"`
	InverseRelations struct {
		Nodes []struct {
			Type  string `json:"type"`
			Issue struct {
				ID    string `json:"id"`
				State struct {
					Type string `json:"type"`
				} `json:"state"`
			} `json:"issue"`
		} `json:"nodes"`
	} `json:"inverseRelations"`
}

// finished says a workflow state type ends an issue.
func finished(stateType string) bool { return stateType == "completed" || stateType == "canceled" }

// external maps an issue to the provider-neutral shape. fallbackScope is used
// when Linear did not say the issue's team.
func (n issueNode) external(fallbackScope string) domain.ExternalIssue {
	ex := domain.ExternalIssue{
		Ref:       refPrefix + n.ID,
		Scope:     fallbackScope,
		Number:    n.Number,
		Key:       n.Identifier,
		URL:       n.URL,
		Title:     n.Title,
		Open:      !finished(n.State.Type),
		UpdatedAt: n.UpdatedAt,
		SubIssues: len(n.Children.Nodes),
	}
	if n.Team != nil && n.Team.Key != "" {
		ex.Scope = n.Team.Key
	}
	if n.Description != nil {
		ex.Body = *n.Description
	}
	if n.Creator != nil {
		ex.Author = n.Creator.Name
	}
	for _, l := range n.Labels.Nodes {
		ex.Labels = append(ex.Labels, l.Name)
	}
	for _, r := range n.InverseRelations.Nodes {
		if r.Type == "blocks" && !finished(r.Issue.State.Type) {
			ex.OpenBlockers++
		}
	}
	return ex
}

// issueID extracts the issue uuid from a Ref.
func issueID(ref string) (string, error) {
	id, ok := strings.CutPrefix(ref, refPrefix)
	if !ok || id == "" {
		return "", fmt.Errorf("linear: %q is not a Linear issue ref", ref)
	}
	return id, nil
}

// gone maps Linear's "entity not found" to domain.ErrExternalIssueGone.
func gone(ref string, err error) error {
	var ae *APIError
	if errors.As(err, &ae) && ae.notFound() {
		return fmt.Errorf("linear: issue %s: %w", ref, domain.ErrExternalIssueGone)
	}
	return err
}

func asAPIError(err error, target **APIError) bool { return errors.As(err, target) }
