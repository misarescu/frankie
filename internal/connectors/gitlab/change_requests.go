package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

type mergeRequest struct {
	IID            int    `json:"iid"`
	WebURL         string `json:"web_url"`
	State          string `json:"state"` // opened, closed, merged, locked
	SHA            string `json:"sha"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	SquashSHA      string `json:"squash_commit_sha"`
	HasConflicts   bool   `json:"has_conflicts"`
}

// mergedSHA is the commit the merge put on the target branch. With the merge
// commit method a squash merge has both: the squash commit is only the merge
// commit's second parent.
func (m mergeRequest) mergedSHA() string {
	if m.MergeCommitSHA != "" {
		return m.MergeCommitSHA
	}
	return m.SquashSHA
}

// OpenPullRequest opens a GitLab merge request head -> base, or returns the
// existing open MR for that branch pair. Creating is not repeatable blindly:
// after a 5xx or a dropped connection, which may have created the MR, it
// waits, looks for the open MR of the pair and sends the creation again only
// if there is none.
func (c *Client) OpenPullRequest(ctx context.Context, repo, head, base, title, body string) (domain.OpenedChangeRequest, error) {
	backoff := c.retry.Begin(ctx, true)
	for {
		var mr mergeRequest
		err := c.do(ctx, http.MethodPost, projectPath(repo)+"/merge_requests", map[string]any{
			"source_branch": head,
			"target_branch": base,
			"title":         title,
			"description":   body,
		}, &mr)
		if err == nil {
			return domain.OpenedChangeRequest{Number: mr.IID, URL: mr.WebURL, Head: mr.SHA}, nil
		}
		var se *StatusError
		if errors.As(err, &se) && se.Code == http.StatusConflict {
			existing, found, lerr := c.openMergeRequestOf(ctx, repo, head, base)
			if lerr != nil {
				return domain.OpenedChangeRequest{}, lerr
			}
			if !found {
				return domain.OpenedChangeRequest{}, fmt.Errorf("gitlab: MR for %s reported as existing but not found", head)
			}
			return existing, nil
		}
		// A failure send did not wait out for a POST, but would for a PUT, may
		// have created the MR.
		_, waitedOut := c.classify(http.MethodPost, err)
		d, maybeRan := c.classify(http.MethodPut, err)
		if waitedOut || !maybeRan || !backoff.Wait(ctx, d) {
			return domain.OpenedChangeRequest{}, err
		}
		if existing, found, lerr := c.openMergeRequestOf(ctx, repo, head, base); lerr == nil && found {
			return existing, nil
		}
	}
}

// openMergeRequestOf finds the open MR from head to base.
func (c *Client) openMergeRequestOf(ctx context.Context, repo, head, base string) (domain.OpenedChangeRequest, bool, error) {
	q := url.Values{"state": {"opened"}, "source_branch": {head}, "target_branch": {base}}
	var existing []mergeRequest
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/merge_requests?"+q.Encode(), nil, &existing); err != nil {
		return domain.OpenedChangeRequest{}, false, err
	}
	if len(existing) == 0 {
		return domain.OpenedChangeRequest{}, false, nil
	}
	return domain.OpenedChangeRequest{Number: existing[0].IID, URL: existing[0].WebURL, Head: existing[0].SHA}, true, nil
}

// ChangeRequestStatus reports whether merge request number is open, merged, or closed.
func (c *Client) ChangeRequestStatus(ctx context.Context, repo string, number int) (domain.ChangeRequestStatus, error) {
	var mr mergeRequest
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/merge_requests/%d", projectPath(repo), number), nil, &mr); err != nil {
		return "", err
	}
	switch mr.State {
	case "merged":
		return domain.ChangeRequestMerged, nil
	case "closed":
		return domain.ChangeRequestClosed, nil
	case "opened", "locked":
		return domain.ChangeRequestOpen, nil
	default:
		return "", fmt.Errorf("gitlab: merge request %s!%d has unknown state %q", repo, number, mr.State)
	}
}

// MergeChangeRequest merges merge request number at req.HeadSHA.
func (c *Client) MergeChangeRequest(ctx context.Context, repo string, number int, req domain.MergeRequest) (string, error) {
	if err := req.Validate(); err != nil {
		return "", err
	}

	body := map[string]any{
		"sha":    req.HeadSHA,
		"squash": req.Method == domain.MergeSquash,
	}
	if req.Title != "" {
		msg := req.Title
		if req.Message != "" {
			msg += "\n\n" + req.Message
		}
		if req.Method == domain.MergeSquash {
			body["squash_commit_message"] = msg
		} else {
			body["merge_commit_message"] = msg
		}
	}

	var out mergeRequest
	err := c.do(ctx, http.MethodPut, fmt.Sprintf("%s/merge_requests/%d/merge", projectPath(repo), number), body, &out)
	if err == nil {
		sha := out.mergedSHA()
		if sha == "" {
			sha = out.SHA
		}
		return sha, nil
	}

	var se *StatusError
	if !errors.As(err, &se) {
		return "", err
	}
	switch se.Code {
	case http.StatusConflict, http.StatusMethodNotAllowed, http.StatusNotAcceptable, http.StatusUnprocessableEntity:
		mr, gerr := c.getMergeRequest(ctx, repo, number)
		if gerr != nil {
			return "", err
		}
		if mr.State == "merged" {
			if mr.SHA == req.HeadSHA {
				return mr.mergedSHA(), nil
			}
			return "", fmt.Errorf("%w: %s!%d merged at %s", domain.ErrHeadMoved, repo, number, mr.SHA)
		}
		if mr.SHA != "" && mr.SHA != req.HeadSHA {
			return "", fmt.Errorf("%w: %s!%d is at %s", domain.ErrHeadMoved, repo, number, mr.SHA)
		}
		return "", fmt.Errorf("%w: %s", domain.ErrNotMergeable, se.Body)
	default:
		return "", err
	}
}

func (c *Client) getMergeRequest(ctx context.Context, repo string, number int) (mergeRequest, error) {
	var mr mergeRequest
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/merge_requests/%d", projectPath(repo), number), nil, &mr)
	return mr, err
}

// CloseChangeRequest closes a GitLab merge request, optionally leaving a note.
func (c *Client) CloseChangeRequest(ctx context.Context, repo string, number int, comment string) error {
	mr, err := c.getMergeRequest(ctx, repo, number)
	if err != nil {
		return err
	}
	if mr.State == "merged" {
		return fmt.Errorf("gitlab: merge request %s!%d is already merged", repo, number)
	}
	if mr.State == "closed" {
		return nil
	}
	if comment != "" {
		if err := c.do(ctx, http.MethodPost, fmt.Sprintf("%s/merge_requests/%d/notes", projectPath(repo), number), map[string]string{"body": comment}, nil); err != nil {
			return err
		}
	}
	return c.do(ctx, http.MethodPut, fmt.Sprintf("%s/merge_requests/%d", projectPath(repo), number), map[string]string{"state_event": "close"}, nil)
}

// maxListPages bounds the open merge requests read for one project (100 per
// page); a project with more open ones is checked for the newest.
const maxListPages = 10

// ListOpenChangeRequests lists the open merge requests of repo, newest first,
// with what the preview checks need: the head, and whether the source branch
// is in another project (D158).
func (c *Client) ListOpenChangeRequests(ctx context.Context, repo string) ([]domain.OpenChangeRequest, error) {
	var out []domain.OpenChangeRequest
	for page := 1; page <= maxListPages; page++ {
		var mrs []struct {
			IID             int    `json:"iid"`
			WebURL          string `json:"web_url"`
			Title           string `json:"title"`
			Draft           bool   `json:"draft"`
			SHA             string `json:"sha"`
			SourceBranch    string `json:"source_branch"`
			TargetBranch    string `json:"target_branch"`
			SourceProjectID int64  `json:"source_project_id"`
			TargetProjectID int64  `json:"target_project_id"`
		}
		q := url.Values{"state": {"opened"}, "order_by": {"created_at"}, "sort": {"desc"}, "per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/merge_requests?"+q.Encode(), nil, &mrs); err != nil {
			return nil, err
		}
		for _, m := range mrs {
			out = append(out, domain.OpenChangeRequest{Number: m.IID, URL: m.WebURL, Title: m.Title, Branch: m.SourceBranch,
				BaseBranch: m.TargetBranch, HeadSHA: m.SHA, Fork: m.SourceProjectID != m.TargetProjectID, Draft: m.Draft})
		}
		if len(mrs) < 100 {
			break
		}
	}
	return out, nil
}

// SetCommitStatus sets the commit status name of sha in repo (D158). Setting
// the same state again changes nothing.
func (c *Client) SetCommitStatus(ctx context.Context, repo, sha, name string, state domain.CheckState, description, targetURL string) error {
	var gl string
	switch state {
	case domain.CheckPending:
		gl = "running"
	case domain.CheckSuccess:
		gl = "success"
	case domain.CheckFailure:
		gl = "failed"
	default:
		return fmt.Errorf("gitlab: commit status of %s: state %q is not pending, success or failure", sha, state)
	}
	body := map[string]string{"state": gl, "name": name, "description": description}
	if targetURL != "" {
		body["target_url"] = targetURL
	}
	return c.do(ctx, http.MethodPost, projectPath(repo)+"/statuses/"+url.PathEscape(sha), body, nil)
}

// CommitStatus reports the combined pipeline job and commit status for sha.
func (c *Client) CommitStatus(ctx context.Context, repo, sha string) (domain.CommitStatus, error) {
	var checks []domain.Check

	var pipelines []struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
		WebURL string `json:"web_url"`
	}
	q := url.Values{"sha": {sha}, "per_page": {"1"}}
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/pipelines?"+q.Encode(), nil, &pipelines); err != nil {
		return domain.CommitStatus{}, err
	}
	if len(pipelines) > 0 {
		var jobs []struct {
			ID     int64  `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
			WebURL string `json:"web_url"`
		}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s/pipelines/%d/jobs?per_page=100", projectPath(repo), pipelines[0].ID), nil, &jobs); err != nil {
			return domain.CommitStatus{}, err
		}
		for _, j := range jobs {
			checks = append(checks, domain.Check{
				ID:      fmt.Sprint(j.ID),
				Name:    j.Name,
				State:   gitlabState(j.Status),
				Summary: j.Status,
				URL:     j.WebURL,
			})
		}
	}

	var statuses []struct {
		Name        string `json:"name"`
		Status      string `json:"status"`
		Description string `json:"description"`
		TargetURL   string `json:"target_url"`
	}
	if err := c.do(ctx, http.MethodGet, projectPath(repo)+"/repository/commits/"+url.PathEscape(sha)+"/statuses?per_page=100", nil, &statuses); err == nil {
		for _, st := range statuses {
			checks = append(checks, domain.Check{
				Name:    st.Name,
				State:   gitlabState(st.Status),
				Summary: st.Description,
				URL:     st.TargetURL,
			})
		}
	}

	return domain.CommitStatus{SHA: sha, State: domain.CombineChecks(checks), Checks: checks}, nil
}

func gitlabState(s string) domain.CheckState {
	switch s {
	case "success", "skipped", "manual":
		return domain.CheckSuccess
	case "created", "waiting_for_resource", "preparing", "pending", "running", "scheduled":
		return domain.CheckPending
	default:
		return domain.CheckFailure
	}
}

// CheckLog fetches a GitLab CI job trace and bounds it to limits.
func (c *Client) CheckLog(ctx context.Context, repo string, check domain.Check, limits domain.CILogLimits) (string, error) {
	if check.ID == "" {
		return "", nil
	}
	data, err := c.send(ctx, http.MethodGet, fmt.Sprintf("%s/jobs/%s/trace", projectPath(repo), url.PathEscape(check.ID)), nil)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusForbidden) {
			return "", nil
		}
		return "", err
	}
	return trimLog(string(data), limits), nil
}

func trimLog(raw string, limits domain.CILogLimits) string {
	limits = limits.WithDefaults()
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	if len(lines) > limits.Lines {
		lines = lines[len(lines)-limits.Lines:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > limits.Bytes {
		out = out[len(out)-limits.Bytes:]
	}
	return out
}
