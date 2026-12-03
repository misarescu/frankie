// Package gitops is what the drivers that deploy by committing to a GitOps
// repository share (D117, D208): the target's config, the commit that sets a
// stage's image tag in a kustomization, finding that commit again on a retry,
// and the commit that puts the previous tag back. A driver wraps it with how
// it learns that the target runs the tag. The git provider is the only
// credential involved (D108).
package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

// Repo is what the drivers need of the git provider; *github.Client is one.
type Repo interface {
	ReadFile(ctx context.Context, repo, path, ref string) (domain.RepoFile, bool, error)
	WriteFile(ctx context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error)
	FileCommits(ctx context.Context, repo, path, branch string, limit int) ([]domain.Commit, error)
}

// Target is the part of a stage's config that says which file a release's
// image tag goes to.
type Target struct {
	// Repo is the GitOps repository, "owner/name".
	Repo string `json:"repo"`
	// Branch is the branch the target syncs; default main.
	Branch string `json:"branch,omitempty"`
	// Path is the kustomization.yaml that pins the stage's image.
	Path string `json:"path"`
	// Image is the images entry whose newTag a release sets.
	Image string `json:"image"`
	// Tag renders a release's image tag from {sha} and {short} (7
	// characters); default "sha-{short}".
	Tag string `json:"tag,omitempty"`
}

var (
	repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	// TagRE is what an image tag looks like.
	TagRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// Defaults fills the fields a config may leave out.
func (t *Target) Defaults() {
	if t.Branch == "" {
		t.Branch = "main"
	}
	if t.Tag == "" {
		t.Tag = "sha-{short}"
	}
}

// Check reports what is wrong with the target, which has its defaults.
func (t Target) Check() []error {
	errs := CheckShared(t.Repo, t.Branch, t.Path, t.Tag)
	if t.Image == "" || strings.ContainsAny(t.Image, " \t\"'#") {
		errs = append(errs, fmt.Errorf("image %q is not an image name", t.Image))
	}
	return errs
}

// CheckShared checks the fields every GitOps driver has: the repository, its
// branch, the file the driver writes and the image tag template.
func CheckShared(repo, branch, file, tag string) []error {
	var errs []error
	if !repoRE.MatchString(repo) {
		errs = append(errs, fmt.Errorf("repo %q is not owner/name", repo))
	}
	if strings.ContainsAny(branch, " ~^:?*[\\") || strings.HasPrefix(branch, "-") || strings.Contains(branch, "..") {
		errs = append(errs, fmt.Errorf("branch %q is not a branch name", branch))
	}
	yamlFile := strings.HasSuffix(file, ".yaml") || strings.HasSuffix(file, ".yml")
	if file == "" || path.IsAbs(file) || path.Clean(file) != file || strings.HasPrefix(file, "../") || !yamlFile {
		errs = append(errs, fmt.Errorf("path %q must be a clean relative path to a .yaml file", file))
	}
	if !strings.Contains(tag, "{sha}") && !strings.Contains(tag, "{short}") {
		errs = append(errs, fmt.Errorf("tag %q names neither {sha} nor {short}", tag))
	} else if !TagRE.MatchString(RenderTag(tag, strings.Repeat("a", 40))) {
		errs = append(errs, fmt.Errorf("tag %q does not render an image tag", tag))
	}
	return errs
}

// CheckURL checks raw is an http(s) URL without credentials.
func CheckURL(name, raw string) error {
	if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s %q must be an http(s) URL without credentials", name, raw)
	}
	return nil
}

// RenderTag is a release's image tag.
func RenderTag(tmpl, sha string) string {
	return strings.NewReplacer("{sha}", sha, "{short}", Short(sha)).Replace(tmpl)
}

// Short is a commit's first 7 characters.
func Short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// State is a driver's record of a deployment.
type State struct {
	// Commit set the release's tag; empty when the stage already ran it.
	Commit      string `json:"commit,omitempty"`
	Tag         string `json:"tag,omitempty"`
	PreviousTag string `json:"previousTag,omitempty"`
	// RevertCommit put PreviousTag back.
	RevertCommit string `json:"revertCommit,omitempty"`
}

// DecodeState reads a deployment's state.
func DecodeState(name string, raw json.RawMessage) (State, error) {
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, fmt.Errorf("%w: %s state: %w", drivers.ErrInvalidRequest, name, err)
	}
	return st, nil
}

// Encode returns st as a driver state.
func Encode(name string, st State) (drivers.State, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("%s: encode state: %w", name, err)
	}
	return b, nil
}

// ErrMovedOn means the stage pins another tag than the deployment set: a
// later change, which a rollback must not undo.
var ErrMovedOn = errors.New("the stage moved on since the deployment")

// Deployer commits tags for the driver called Name.
type Deployer struct {
	Name string
	Repo Repo
}

func publishMarker(id fmt.Stringer) string  { return "Frankie-Deployment: " + id.String() }
func rollbackMarker(id fmt.Stringer) string { return "Frankie-Rollback: " + id.String() }

// Publish commits the release's tag to the stage's kustomization unless the
// stage already pins it. A retry finds the commit an earlier attempt made by
// the deployment's marker in its message.
func (d Deployer) Publish(ctx context.Context, t Target, st State, r drivers.Request) (State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	f, current, err := d.read(ctx, t, t.Branch)
	if err != nil {
		return State{}, err
	}
	target := RenderTag(t.Tag, r.Subject.SHA)
	if current == target {
		if st.Commit == "" {
			// Ours from an earlier attempt, or the stage already ran it.
			if c, prev, err := d.findCommit(ctx, t, publishMarker(r.Deployment.ID)); err != nil {
				return State{}, err
			} else if c != "" {
				st.Commit, st.PreviousTag = c, prev
			}
		}
		st.Tag = target
		return st, nil
	}
	content, err := SetImageTag(f.Content, t.Image, target)
	if err != nil {
		return State{}, fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	msg := fmt.Sprintf("Release %s to %s\n\n%s now runs %s:%s (was %s), for Frankie release %s.\n\n%s",
		Short(r.Subject.SHA), r.Stage.Name, r.Stage.Name, t.Image, target, current, r.Subject.ReleaseID, publishMarker(r.Deployment.ID))
	commit, err := d.Repo.WriteFile(ctx, t.Repo, t.Path, t.Branch, content, f.BlobSHA, msg)
	if err != nil {
		return State{}, fmt.Errorf("%s: commit %s to %s: %w", d.Name, target, t.Repo, err)
	}
	return State{Commit: commit, Tag: target, PreviousTag: current}, nil
}

// Rollback commits the previous tag back while the stage still pins the
// deployment's. Nothing to undo when the deployment changed nothing; done when
// the previous tag is back.
func (d Deployer) Rollback(ctx context.Context, t Target, st State, r drivers.Request) (State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	if st.Commit == "" {
		return st, nil
	}
	if st.PreviousTag == "" {
		return State{}, fmt.Errorf("%w: %s: the tag before %s is unknown", drivers.ErrInvalidRequest, d.Name, st.Commit)
	}
	f, current, err := d.read(ctx, t, t.Branch)
	if err != nil {
		return State{}, err
	}
	switch current {
	case st.PreviousTag:
		return st, nil
	case st.Tag:
	default:
		return State{}, fmt.Errorf("%w: %s pins %s, not %s", ErrMovedOn, t.Path, current, st.Tag)
	}
	content, err := SetImageTag(f.Content, t.Image, st.PreviousTag)
	if err != nil {
		return State{}, err
	}
	msg := fmt.Sprintf("Roll back %s to %s\n\nReverts %s: Frankie release %s failed on %s.\n\n%s",
		r.Stage.Name, st.PreviousTag, Short(st.Commit), r.Subject.ReleaseID, r.Stage.Name, rollbackMarker(r.Deployment.ID))
	commit, err := d.Repo.WriteFile(ctx, t.Repo, t.Path, t.Branch, content, f.BlobSHA, msg)
	if err != nil {
		return State{}, fmt.Errorf("%s: roll back %s: %w", d.Name, t.Repo, err)
	}
	st.RevertCommit = commit
	return st, nil
}

// read returns the kustomization at ref and the tag it pins.
func (d Deployer) read(ctx context.Context, t Target, ref string) (domain.RepoFile, string, error) {
	f, found, err := d.Repo.ReadFile(ctx, t.Repo, t.Path, ref)
	if err != nil {
		return domain.RepoFile{}, "", fmt.Errorf("%s: read %s: %w", d.Name, t.Path, err)
	}
	if !found {
		return domain.RepoFile{}, "", fmt.Errorf("%w: %s: no %s in %s at %s", drivers.ErrInvalidConfig, d.Name, t.Path, t.Repo, ref)
	}
	tag, err := ImageTag(f.Content, t.Image)
	if err != nil {
		return domain.RepoFile{}, "", fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	return f, tag, nil
}

// findCommit finds the latest commit of the kustomization whose message
// carries marker, and the tag its parent pinned.
func (d Deployer) findCommit(ctx context.Context, t Target, marker string) (commit, previousTag string, err error) {
	commits, err := d.Repo.FileCommits(ctx, t.Repo, t.Path, t.Branch, 30)
	if err != nil {
		return "", "", fmt.Errorf("%s: history of %s: %w", d.Name, t.Path, err)
	}
	for _, c := range commits {
		if !strings.Contains(c.Message, marker) {
			continue
		}
		if c.ParentSHA == "" {
			return c.SHA, "", nil
		}
		_, prev, err := d.read(ctx, t, c.ParentSHA)
		if err != nil {
			return "", "", err
		}
		return c.SHA, prev, nil
	}
	return "", "", nil
}
