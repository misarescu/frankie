package domain

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// AgentProposedLabel marks an issue an agent opened with the open-issue tool
// (D177). Frankie writes it with the intake label, so the issue reaches the
// board as a draft and the board and the issue page say who proposed it.
const AgentProposedLabel = "agent-proposed"

// Limits of the open-issue tool. A step opens at most MaxAgentIssuesPerStep
// issues: a follow-up is a rare, deliberate act, and the cap keeps a confused
// agent from filling the board.
const (
	MaxAgentIssuesPerStep = 5
	MaxAgentIssueTitle    = 256
	MaxAgentIssueBody     = 32 << 10
)

// AgentIssueRequest is what an agent asks to open with the open-issue tool.
type AgentIssueRequest struct {
	Type  IssueType `json:"type"`
	Title string    `json:"title"`
	Body  string    `json:"body"`
}

// Normalize trims the title and defaults the type to task.
func (r *AgentIssueRequest) Normalize() {
	r.Title = strings.TrimSpace(r.Title)
	if r.Type == "" {
		r.Type = IssueTask
	}
}

// Validate checks a normalized request. An agent opens issues, tasks, bugs and
// stories; epics are for people and the planner.
func (r AgentIssueRequest) Validate() error {
	switch {
	case r.Type != IssueTask && r.Type != IssueBug && r.Type != IssueStory && r.Type != IssueGeneric:
		return fmt.Errorf("type %q: an agent opens an issue, a task, a bug or a story", r.Type)
	case r.Title == "":
		return fmt.Errorf("the title is empty")
	case utf8.RuneCountInString(r.Title) > MaxAgentIssueTitle:
		return fmt.Errorf("the title is longer than %d characters", MaxAgentIssueTitle)
	case len(r.Body) > MaxAgentIssueBody:
		return fmt.Errorf("the body is longer than %d bytes", MaxAgentIssueBody)
	}
	return nil
}

// titleTrailing is what a title may end with that does not make it another
// title: spaces and ASCII punctuation. The store query folds the same set.
const titleTrailing = " .,;:!?'\"`)-"

// FoldTitle is a title as compared for a duplicate proposal (D268): lower case,
// runs of white space as one space, no trailing punctuation.
func FoldTitle(title string) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(title), " ")), titleTrailing)
}
