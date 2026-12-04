package intake

import (
	"context"
	"fmt"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// maxTreeIssues bounds one project's tree per poll.
const maxTreeIssues = 500

// treeNode is one issue of the tree with its relations inside the tree.
type treeNode struct {
	issue     domain.ExternalIssue
	labeled   bool
	parent    string   // ref of the issue that listed this one as a sub-issue
	children  []string // refs
	blockedBy []string // refs
	closed    []string // refs of closed sub-issues, outside the tree (D203)
}

// tree is what intake syncs for a project (D60): the open issues carrying the
// label, their open sub-issues all the way down, and the open issues of the same
// scope any of them is blocked by (with their sub-issues and blockers in turn), so
// no dependency points outside the factory's store.
type tree struct {
	order []string // refs in discovery order
	nodes map[string]*treeNode
}

// collectTree walks the project's tracker from the issues q selects: the ones
// carrying the intake label, or the project's filter (D213 (5)). It fails if any
// listing fails: a partial tree would drop parents and dependencies the source
// still has.
func collectTree(ctx context.Context, src tracker.Tracker, q tracker.Query) (*tree, error) {
	scope := src.Scope()
	labeled, err := src.List(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list %s issues %s: %w", scope, describeQuery(q), err)
	}
	t := &tree{nodes: map[string]*treeNode{}}
	var queue []string
	add := func(e domain.ExternalIssue) (string, error) {
		if _, ok := t.nodes[e.Ref]; !ok {
			if len(t.nodes) >= maxTreeIssues {
				return "", fmt.Errorf("%s: more than %d issues to sync", scope, maxTreeIssues)
			}
			t.nodes[e.Ref] = &treeNode{issue: e}
			t.order = append(t.order, e.Ref)
			queue = append(queue, e.Ref)
		}
		return e.Ref, nil
	}
	for _, e := range labeled {
		if _, err := add(e); err != nil {
			return nil, err
		}
		t.nodes[e.Ref].labeled = true
	}
	for len(queue) > 0 {
		n := t.nodes[queue[0]]
		queue = queue[1:]
		if n.issue.SubIssues > 0 {
			subs, err := src.Children(ctx, n.issue)
			if err != nil {
				return nil, fmt.Errorf("sub-issues of %s: %w", n.issue.Ref, err)
			}
			for _, sub := range subs {
				if !sameScope(sub.Scope, scope) {
					continue
				}
				if !sub.Open {
					n.closed = append(n.closed, sub.Ref)
					continue
				}
				ref, err := add(sub)
				if err != nil {
					return nil, err
				}
				t.nodes[ref].parent = n.issue.Ref
				n.children = append(n.children, ref)
			}
		}
		if n.issue.OpenBlockers > 0 {
			blockers, err := src.BlockedBy(ctx, n.issue)
			if err != nil {
				return nil, fmt.Errorf("blockers of %s: %w", n.issue.Ref, err)
			}
			for _, b := range blockers {
				// A closed blocker is done; one in another scope is not this project's.
				if !b.Open || !sameScope(b.Scope, scope) {
					continue
				}
				ref, err := add(b)
				if err != nil {
					return nil, err
				}
				n.blockedBy = append(n.blockedBy, ref)
			}
		}
	}
	return t, nil
}

// describeQuery says what a query selects, for an error.
func describeQuery(q tracker.Query) string {
	if q.Filter != "" {
		return "matching its filter"
	}
	return "labeled " + q.Label
}

// issueType is the node's type: from the source, else from its place in the tree (D60).
func (t *tree) issueType(n *treeNode) domain.IssueType {
	if typ, ok := domain.SourceIssueType(n.issue); ok {
		return typ
	}
	grandchildren := false
	for _, c := range n.children {
		grandchildren = grandchildren || t.nodes[c].issue.SubIssues > 0
	}
	return domain.InferIssueType(n.issue.SubIssues > 0, grandchildren)
}

func sameScope(a, b string) bool { return strings.EqualFold(a, b) }
