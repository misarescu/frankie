// Package flagd holds the release driver that rolls feature flags out (D160).
// A flag chooses who sees what is already deployed, so the `flagd` driver
// changes no deployment: it edits a flagd flag definition file in the GitOps
// repository (Flux applies it, a commit can be reverted) and learns what flagd
// serves from its OFREP endpoint. It is progressive: Promote moves one flag a
// step on, from off to the project's internal users, a test pool, a share of
// everyone, and everyone. Like the flux driver (D117) it holds no credential
// for the target's cluster; it writes through the git provider.
package flagd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
)

// Name is how stages name the driver.
const Name = "flagd"

// Repo is what the driver needs of the git provider; *github.Client is one.
type Repo interface {
	ReadFile(ctx context.Context, repo, path, ref string) (domain.RepoFile, bool, error)
	WriteFile(ctx context.Context, repo, path, branch string, content []byte, blobSHA, message string) (string, error)
}

// Driver implements drivers.Driver and drivers.StepChecker.
type Driver struct {
	repo Repo
	http *http.Client
}

// New returns the driver; client asks flagd's OFREP endpoints (default:
// 10-second timeout).
func New(repo Repo, client *http.Client) *Driver {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Driver{repo: repo, http: client}
}

// state is the driver's record of a deployment: for each flag it changed, what
// to put back and what flagd should serve now.
type state struct {
	Flags map[string]flagState `json:"flags,omitempty"`
	// Commit is the deployment's latest commit.
	Commit string `json:"commit,omitempty"`
}

type flagState struct {
	// Previous is the definition the deployment replaced; empty when the
	// deployment added the flag.
	Previous json.RawMessage `json:"previous,omitempty"`
	// Revision is the revision flagd should serve for the flag; empty with
	// Absent unset when it need not wait for one.
	Revision string `json:"revision,omitempty"`
	// Absent: flagd should serve no such flag, because a rollback removed it.
	Absent bool `json:"absent,omitempty"`
}

// Name implements drivers.Driver.
func (d *Driver) Name() string { return Name }

// Capabilities implements drivers.Driver: progressive, rollback by restoring
// the definitions a deployment replaced, health from flagd's own answers.
func (d *Driver) Capabilities() drivers.Capabilities {
	return drivers.Capabilities{Rollback: true, Progressive: true, Health: true}
}

// ValidateConfig implements drivers.Driver.
func (d *Driver) ValidateConfig(_ context.Context, config json.RawMessage) error {
	if _, err := parseConfig(config); err != nil {
		return fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	return nil
}

func marker(id fmt.Stringer) string { return "Frankie-Deployment: " + id.String() }

// Publish implements drivers.Driver: it adds each of the release's flags the
// file lacks as off, in one commit. A flag the file has already is left as it
// is; one that carries this deployment's off revision is ours from an earlier
// attempt. A release without flags changes nothing.
func (d *Driver) Publish(ctx context.Context, r drivers.Request) (drivers.State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	cfg, st, err := d.load(r)
	if err != nil {
		return nil, err
	}
	if len(r.Subject.Flags) == 0 {
		return encode(st)
	}
	f, doc, err := d.read(ctx, cfg)
	if err != nil {
		return nil, err
	}
	offRev := revision(r.Deployment.ID, off)
	var added []string
	for _, key := range r.Subject.Flags {
		if _, ok := st.Flags[key]; ok {
			continue
		}
		cur, present := doc.get(key)
		switch {
		case !present:
			def, err := cfg.definition(off, offRev)
			if err != nil {
				return nil, err
			}
			doc.set(key, def)
			st.Flags[key] = flagState{Revision: offRev}
			added = append(added, key)
		case revisionOf(cur) == offRev:
			st.Flags[key] = flagState{Revision: offRev}
		}
	}
	if len(added) == 0 {
		return encode(st)
	}
	msg := fmt.Sprintf("Add %s to %s, off\n\nFrankie release %s introduces them; nobody sees them until a rollout step promotes them.\n\n%s",
		strings.Join(added, ", "), r.Stage.Name, r.Subject.ReleaseID, marker(r.Deployment.ID))
	if st.Commit, err = d.write(ctx, cfg, f, doc, msg); err != nil {
		return nil, err
	}
	return encode(st)
}

// Promote implements drivers.Driver: it sets step.Flag to the step's state in
// one commit, keeping the definition it replaced for Rollback. A flag already
// at the step's definition is not committed again.
func (d *Driver) Promote(ctx context.Context, r drivers.Request, step drivers.RolloutStep) (drivers.State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	cfg, st, err := d.load(r)
	if err != nil {
		return nil, err
	}
	if step.Flag == "" {
		return nil, fmt.Errorf("%w: flagd: promote needs the step's flag", drivers.ErrInvalidRequest)
	}
	l, err := levelOf(step)
	if err != nil {
		return nil, fmt.Errorf("%w: flagd: %w", drivers.ErrInvalidRequest, err)
	}
	rev := revision(r.Deployment.ID, l)
	want, err := cfg.definition(l, rev)
	if err != nil {
		return nil, err
	}
	f, doc, err := d.read(ctx, cfg)
	if err != nil {
		return nil, err
	}
	cur, present := doc.get(step.Flag)
	if !present {
		return nil, fmt.Errorf("%w: flagd: %s has no flag %s to promote", drivers.ErrInvalidRequest, cfg.Path, step.Flag)
	}
	rec, known := st.Flags[step.Flag]
	if !known {
		rec.Previous, err = json.Marshal(cur)
		if err != nil {
			return nil, fmt.Errorf("flagd: encode %s: %w", step.Flag, err)
		}
		if strings.HasPrefix(revisionOf(cur), r.Deployment.ID.String()+"/") {
			// Promoted by an earlier attempt of this deployment whose state was
			// lost: what it replaced is unknown, off is the safe thing to restore.
			if rec.Previous, err = d.offDefinition(cfg, r.Deployment.ID); err != nil {
				return nil, err
			}
		}
	}
	rec.Revision, rec.Absent = rev, false
	st.Flags[step.Flag] = rec
	if same(cur, want) {
		return encode(st)
	}
	doc.set(step.Flag, want)
	msg := fmt.Sprintf("Flag %s on %s: %s\n\nFrankie release %s promotes it, as its rollout says.\n\n%s",
		step.Flag, r.Stage.Name, describe(l), r.Subject.ReleaseID, marker(r.Deployment.ID))
	if st.Commit, err = d.write(ctx, cfg, f, doc, msg); err != nil {
		return nil, err
	}
	return encode(st)
}

// ErrMovedOn means a flag carries another revision than the deployment set: a
// later change, which a rollback must not undo.
var ErrMovedOn = errors.New("flagd: a flag moved on since the deployment")

// Rollback implements drivers.Driver: it puts back the definition of each flag
// the deployment changed, and removes the ones it added, in one commit, while
// each still carries the deployment's revision. Nothing is written if one has
// moved on. Flags already back are left alone, so repeating it is harmless.
func (d *Driver) Rollback(ctx context.Context, r drivers.Request) (drivers.State, error) {
	ctx = connectors.WithFallbackRepo(ctx, r.Subject.Repo)
	cfg, st, err := d.load(r)
	if err != nil {
		return nil, err
	}
	if len(st.Flags) == 0 {
		return encode(st)
	}
	f, doc, err := d.read(ctx, cfg)
	if err != nil {
		return nil, err
	}
	var restored, moved []string
	for _, key := range slices.Sorted(maps.Keys(st.Flags)) {
		rec := st.Flags[key]
		var prev map[string]any
		if len(rec.Previous) > 0 {
			if prev, err = asMap(rec.Previous); err != nil {
				return nil, fmt.Errorf("%w: flagd state of %s: %w", drivers.ErrInvalidRequest, key, err)
			}
		}
		cur, present := doc.get(key)
		switch {
		case prev == nil && !present, prev != nil && present && same(cur, prev):
		case present && rec.Revision != "" && revisionOf(cur) == rec.Revision:
			doc.set(key, prev)
			restored = append(restored, key)
		default:
			moved = append(moved, key)
		}
		rec.Revision, rec.Absent = "", prev == nil
		if prev != nil {
			rec.Revision = revisionOf(prev)
		}
		st.Flags[key] = rec
	}
	if len(moved) > 0 {
		return nil, fmt.Errorf("%w: %s changed since release %s", ErrMovedOn, strings.Join(moved, ", "), r.Subject.ReleaseID)
	}
	if len(restored) == 0 {
		return encode(st)
	}
	msg := fmt.Sprintf("Roll back %s on %s\n\nReverts what Frankie release %s did to them.\n\n%s",
		strings.Join(restored, ", "), r.Stage.Name, r.Subject.ReleaseID, marker(r.Deployment.ID))
	if st.Commit, err = d.write(ctx, cfg, f, doc, msg); err != nil {
		return nil, err
	}
	return encode(st)
}

func (d *Driver) load(r drivers.Request) (Config, state, error) {
	cfg, err := parseConfig(r.Stage.Config)
	if err != nil {
		return Config{}, state{}, fmt.Errorf("%w: %w", drivers.ErrInvalidConfig, err)
	}
	st := state{Flags: map[string]flagState{}}
	if err := json.Unmarshal(r.Deployment.State, &st); err != nil {
		return Config{}, state{}, fmt.Errorf("%w: flagd state: %w", drivers.ErrInvalidRequest, err)
	}
	if st.Flags == nil {
		st.Flags = map[string]flagState{}
	}
	return cfg, st, nil
}

// read returns the flag file at the branch's head.
func (d *Driver) read(ctx context.Context, cfg Config) (domain.RepoFile, *document, error) {
	f, found, err := d.repo.ReadFile(ctx, cfg.Repo, cfg.Path, cfg.Branch)
	if err != nil {
		return domain.RepoFile{}, nil, fmt.Errorf("flagd: read %s: %w", cfg.Path, err)
	}
	if !found {
		return domain.RepoFile{}, nil, fmt.Errorf("%w: flagd: no %s in %s at %s", drivers.ErrInvalidConfig, cfg.Path, cfg.Repo, cfg.Branch)
	}
	doc, err := parseDocument(f.Content)
	if err != nil {
		return domain.RepoFile{}, nil, fmt.Errorf("%w: flagd: %s: %w", drivers.ErrInvalidConfig, cfg.Path, err)
	}
	return f, doc, nil
}

// write commits doc over the file f it was read from. A file that changed
// since is refused, not overwritten: the error wraps the provider's.
func (d *Driver) write(ctx context.Context, cfg Config, f domain.RepoFile, doc *document, msg string) (string, error) {
	content, err := doc.render()
	if err != nil {
		return "", err
	}
	commit, err := d.repo.WriteFile(ctx, cfg.Repo, cfg.Path, cfg.Branch, content, f.BlobSHA, msg)
	if err != nil {
		return "", fmt.Errorf("flagd: commit to %s in %s: %w", cfg.Path, cfg.Repo, err)
	}
	return commit, nil
}

func (d *Driver) offDefinition(cfg Config, dep uuid.UUID) (json.RawMessage, error) {
	def, err := cfg.definition(off, revision(dep, off))
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(def)
	if err != nil {
		return nil, fmt.Errorf("flagd: encode the off definition: %w", err)
	}
	return b, nil
}

func asMap(raw json.RawMessage) (map[string]any, error) {
	v, err := decodeAny(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not a flag definition")
	}
	return m, nil
}

// describe says where a level puts a flag, for a commit message.
func describe(l level) string {
	if l.state == StepPercentage {
		return fmt.Sprintf("%d%% of users", l.pct)
	}
	return l.state
}

func encode(st state) (drivers.State, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("flagd: encode state: %w", err)
	}
	return b, nil
}

var (
	_ drivers.Driver      = (*Driver)(nil)
	_ drivers.StepChecker = (*Driver)(nil)
)
