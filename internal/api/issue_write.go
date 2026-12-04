package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

const (
	maxNewIssueTitle  = 256
	maxNewIssueLabels = 20
	maxNewIssueLabel  = 50
	maxNewIssueLinks  = 50
)

// issueWriter writes an issue to the project's primary repository and records
// it (D174); *issuewrite.Writer satisfies it.
type issueWriter interface {
	Write(ctx context.Context, req issuewrite.Request) (issuewrite.Result, error)
}

// writer is the configured issue writer, else one over the connection router.
func (s *Server) writer() issueWriter {
	if s.IssueWriter != nil {
		return s.IssueWriter
	}
	if s.Trackers != nil {
		return &issuewrite.Writer{Trackers: s.Trackers, Store: s.Store, Label: s.IntakeLabel}
	}
	if s.Router != nil {
		return &issuewrite.Writer{Trackers: &tracker.HostResolver{Repos: s.Store, Hosts: s.Router}, Store: s.Store, Label: s.IntakeLabel}
	}
	return nil
}

// newIssueRequest is the body of POST /api/projects/{project}/issues.
type newIssueRequest struct {
	Type          string   `json:"type"`
	Title         string   `json:"title"`
	Body          string   `json:"body"`
	ParentKey     string   `json:"parent_key"`
	BlockedByKeys []string `json:"blocked_by_keys"`
	Labels        []string `json:"labels"`
	// Repository is the project's linked repository the change is made in
	// (D189); empty leaves it to the project (its primary).
	Repository string `json:"repository"`
}

// newIssueReply is the written issue as the issue page reads it, with a warning
// when the host took the issue but not its parent or blockers.
type newIssueReply struct {
	issueDetailJSON
	Warning string `json:"warning,omitempty"`
}

// createIssue writes an issue (issue, task, story, epic or bug) to the git host of the
// project's primary repository and records it at once as a draft (D174):
// POST /api/projects/{project}/issues, by key prefix. A member may; the issue is
// attributed to the signed-in person. Nothing written starts by itself (D62).
func (s *Server) createIssue(w http.ResponseWriter, r *http.Request) {
	var req newIssueRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	p, ok, err := s.projectByPrefix(ctx, r.PathValue("project"))
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such project", http.StatusNotFound)
		return
	}
	typ := domain.IssueType(req.Type)
	title := strings.TrimSpace(req.Title)
	switch {
	case !typ.Valid():
		http.Error(w, "type must be issue, epic, story, task or bug", http.StatusBadRequest)
		return
	case title == "":
		http.Error(w, "the title is required", http.StatusBadRequest)
		return
	case utf8.RuneCountInString(title) > maxNewIssueTitle:
		http.Error(w, fmt.Sprintf("the title is longer than %d characters", maxNewIssueTitle), http.StatusBadRequest)
		return
	case len(req.Body) > store.MaxSpecBytes:
		http.Error(w, fmt.Sprintf("the body is longer than %d bytes", store.MaxSpecBytes), http.StatusBadRequest)
		return
	case len(req.BlockedByKeys) > maxNewIssueLinks:
		http.Error(w, fmt.Sprintf("an issue is blocked by at most %d issues", maxNewIssueLinks), http.StatusBadRequest)
		return
	}
	labels, err := cleanLabels(req.Labels)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	wr := s.writer()
	if wr == nil {
		http.Error(w, "no git connection is configured to write issues", http.StatusServiceUnavailable)
		return
	}
	repo, err := s.Store.GetPrimaryRepoForProject(ctx, p.ID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "the project has no repository to write the issue to", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}

	in := issuewrite.Request{ProjectID: p.ID, Type: typ, Title: title, Body: req.Body, Labels: labels, CreatedBy: actorName(r)}
	if name := strings.TrimSpace(req.Repository); name != "" {
		linked, err := s.Store.ListProjectRepos(ctx, p.ID)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		i := slices.IndexFunc(linked, func(l store.ProjectRepo) bool { return strings.EqualFold(l.FullName, name) })
		if i < 0 {
			http.Error(w, fmt.Sprintf("repository: %s is not linked to this project", name), http.StatusBadRequest)
			return
		}
		in.Repository = linked[i].FullName
		if named := domain.ExtractRepo(req.Body); named != "" && !strings.EqualFold(named, in.Repository) {
			http.Error(w, fmt.Sprintf("repository: the body's `Repo:` line names %s, not %s", named, in.Repository), http.StatusBadRequest)
			return
		}
	}
	if req.ParentKey != "" {
		parent, ok, err := s.relatedIssue(ctx, p, req.ParentKey)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, fmt.Sprintf("parent_key: no issue %s in this project", req.ParentKey), http.StatusBadRequest)
			return
		}
		in.Parent = &parent
	}
	for _, key := range req.BlockedByKeys {
		blocker, ok, err := s.relatedIssue(ctx, p, key)
		if err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, fmt.Sprintf("blocked_by_keys: no issue %s in this project", key), http.StatusBadRequest)
			return
		}
		in.BlockedBy = append(in.BlockedBy, blocker)
	}

	res, err := wr.Write(ctx, in)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrIssueRelationUnsupported):
		http.Error(w, "this project's git host cannot keep a parent or blockers on an issue; write the issue without them", http.StatusUnprocessableEntity)
		return
	case errors.Is(err, domain.ErrInvalidParent), errors.Is(err, domain.ErrInvalidDependency), errors.Is(err, domain.ErrDependencyCycle),
		errors.Is(err, issuewrite.ErrNoSourceRef), errors.Is(err, issuewrite.ErrOtherScope):
		http.Error(w, strings.TrimPrefix(err.Error(), "issuewrite: "), http.StatusBadRequest)
		return
	default:
		s.Log.Warn("write issue", "project", p.Name, "repo", repo.FullName, "error", err)
		http.Error(w, "could not write the issue: "+err.Error(), http.StatusBadGateway)
		return
	}
	detail, err := s.issueDetail(ctx, res.Issue)
	if err != nil {
		s.Log.Warn("issue detail", "issue", res.Issue.Key, "error", err)
		http.Error(w, "store error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("issue written", "issue", res.Issue.Key, "type", typ, "source", res.Issue.SourceRef, "by", in.CreatedBy)
	writeJSONStatus(w, http.StatusCreated, newIssueReply{issueDetailJSON: detail, Warning: res.Warning})
}

// relatedIssue finds the issue key names, which must be in project p.
func (s *Server) relatedIssue(ctx context.Context, p domain.Project, key string) (domain.Issue, bool, error) {
	is, err := s.Store.GetIssueByKey(ctx, strings.TrimSpace(key))
	if errors.Is(err, store.ErrNotFound) {
		return domain.Issue{}, false, nil
	}
	if err != nil || is.ProjectID != p.ID {
		return domain.Issue{}, false, err
	}
	return is, true, nil
}

// cleanLabels trims the labels, drops empty and repeated ones and bounds them.
func cleanLabels(in []string) ([]string, error) {
	var out []string
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" || containsFold(out, l) {
			continue
		}
		if utf8.RuneCountInString(l) > maxNewIssueLabel || strings.ContainsAny(l, ",\n") {
			return nil, fmt.Errorf("label %q is too long or has a comma", l)
		}
		out = append(out, l)
	}
	if len(out) > maxNewIssueLabels {
		return nil, fmt.Errorf("an issue takes at most %d labels", maxNewIssueLabels)
	}
	return out, nil
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
