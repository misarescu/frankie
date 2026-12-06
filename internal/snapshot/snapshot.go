// Package snapshot resolves what a run will execute: the project's workflow
// definition and the roles it uses, read from the base branch head and frozen
// into the workflow input when the run starts (invariant 4, D39, D40).
package snapshot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"time"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/roles"
	"github.com/misarescu/frankie/workflows"
)

// Paths in a project repo.
const (
	WorkflowsDir = ".factory/workflows"
	RolesDir     = ".factory/roles"
)

// Snapshot is everything a run executes, fixed when it starts. Its JSON form is
// part of recorded workflow histories and of runs.workflow_snapshot.
type Snapshot struct {
	Workflow config.Workflow        `json:"workflow"`
	Roles    map[string]config.Role `json:"roles"`
	// Source says where the definition came from: "built-in" or the repo path.
	Source string `json:"source"`
	// BaseSHA is the base branch commit the definition and roles were read at.
	BaseSHA string `json:"baseSHA"`
	// ProtectedPaths are the platform's protected-path patterns plus the
	// repo's own, read from the base branch so a change cannot loosen the
	// rules it is judged by (invariant 6).
	ProtectedPaths []string `json:"protectedPaths,omitempty"`
	// IssueBudgetUSD is the project's cap on what the issue spends on
	// models; zero means the platform's default (D53).
	IssueBudgetUSD float64 `json:"issueBudgetUSD,omitempty"`
	// EgressAllow are the hosts the project adds to the platform's egress
	// list (D80), as the base branch declared them when the run started.
	EgressAllow []string `json:"egressAllow,omitempty"`
	// RoleSizes are the pod sizes the project sets per role (M21, D276), as
	// they stood when the run started and held to the platform's cap; a role
	// without one gets the chart's. Empty in snapshots taken before it.
	RoleSizes map[string]sizing.Size `json:"roleSizes,omitempty"`
	// MergeMethod is how the merge queue merges the run's change request
	// (D88); empty in snapshots taken before it, which never enqueue.
	MergeMethod domain.MergeMethod `json:"mergeMethod,omitempty"`
	// CILogs bound what the merge queue reads of failed CI checks' logs
	// (D120); zero limits are the defaults.
	CILogs domain.CILogLimits `json:"ciLogs,omitzero"`
	// MergeBatchSize is the project's merge.batch.maxSize (M16, D206): how many
	// change requests the merge queue tests together; 0 or 1 is one at a time.
	MergeBatchSize int `json:"mergeBatchSize,omitempty"`
	// MergeBatchWait is the project's merge.batch.wait (M16, D206): how long
	// the queue waits to fill a batch; zero forms it from what is pending.
	MergeBatchWait time.Duration `json:"mergeBatchWait,omitempty"`
	// MergeApproval is whether a person approves the change request before
	// the merge queue takes it (D92): the project's setting, then the issue's
	// labels as the run started.
	MergeApproval bool `json:"mergeApproval,omitempty"`
	// PreviewStage is the project's preview stage, which the workflow's
	// preview gate deploys the change request's head to (D126); nil when the
	// workflow has no preview gate or the project no preview stage, and the
	// gate is then skipped.
	PreviewStage *config.Stage `json:"previewStage,omitempty"`
	// Suites are the project's effective test suites (M20, D215, D242), read
	// from the primary's `.factory/config.yaml` at the base commit: its
	// `checks`, or the implicit lint and test, and the suite `e2e` when it has
	// an `e2e` section. A gate selects from them (config.SelectSuites). Empty
	// in snapshots taken before it, whose gates run their commands as written.
	Suites []config.Suite `json:"suites,omitempty"`
	// Members are the repositories of a project that spans several (M15,
	// D175), in the project's declared order, the primary included; empty for
	// a project with one repository. BaseSHA and ProtectedPaths above are the
	// primary's.
	Members []Member `json:"members,omitempty"`
	// Error is set instead of the rest when the project's configuration is
	// invalid; the run then fails with it, visibly, rather than not starting.
	Error string `json:"error,omitempty"`
}

// Version is the run's workflow version as recorded on the Run: name@version.
func (s Snapshot) Version() string {
	if s.Error != "" {
		return "invalid"
	}
	return fmt.Sprintf("%s@%d", s.Workflow.Name, s.Workflow.Version)
}

// FileReader reads a repo's files at a commit; GitProvider implements it.
type FileReader interface {
	ResolveRef(ctx context.Context, repo, ref string) (string, error)
	FileAt(ctx context.Context, repo, path, ref string) (content []byte, found bool, err error)
}

// ErrInvalid wraps a configuration error the repo must fix; any other error is
// a failure to read and worth retrying.
var ErrInvalid = errors.New("invalid project configuration")

// errRead marks failures to read, so they are not mistaken for invalid content.
var errRead = errors.New("read")

// Resolve reads the project's `.factory/config.yaml`, protected paths,
// workflow definition and roles at the head of baseBranch. Repo definitions and roles take precedence
// over built-in ones of the same name; a project that selects no workflow runs
// the built-in default (workflows.Default).
func Resolve(ctx context.Context, r FileReader, repo, baseBranch string) (Snapshot, error) {
	return ResolveFor(ctx, r, repo, baseBranch, "", nil)
}

// ResolveFor is Resolve for an issue of issueType: the project's definition
// for that type, else its definition, else the platform's for the type (D94).
// ds are the deployment's release drivers, which tell the project's preview
// stage from its release stages.
func ResolveFor(ctx context.Context, r FileReader, repo, baseBranch, issueType string, ds config.StageDrivers) (Snapshot, error) {
	return ResolveForLabels(ctx, r, repo, baseBranch, issueType, nil, ds)
}

// ResolveForLabels is ResolveFor for an issue with labels: a label that
// names or selects a built-in definition (`workflow:<name>`, D269; workflows.ForLabels,
// D163) wins over what the project names, since the issue is a particular kind of work.
func ResolveForLabels(ctx context.Context, r FileReader, repo, baseBranch, issueType string, labels []string, ds config.StageDrivers) (Snapshot, error) {
	return ResolveForRepository(ctx, r, repo, baseBranch, "", "", issueType, labels, "", ds)
}

// ResolveForRepository is ResolveForLabels for an issue made in repo, which
// may be a member of its project rather than the primary (D189, D195). What
// the issue's repository decides is read from it: the workflow and roles,
// protected paths, egress hosts, services and dependencies. What is the
// project's is read from the primary's `.factory/config.yaml` at primaryBranch
// (D175): the issue budget, merge method and approval, CI log limits, preview
// stage and end-to-end suite. An empty primary, or the same repository, reads
// everything from repo. The preview stage deploys the primary (D192), so an
// issue made in a member has none and its preview gate is skipped (D200).
//
// picked is the workflow triage picked for the issue (D220, D270), or "": it
// wins over what the project names, but not over a label.
func ResolveForRepository(ctx context.Context, r FileReader, repo, baseBranch, primary, primaryBranch, issueType string, labels []string, picked string, ds config.StageDrivers) (Snapshot, error) {
	rd, err := open(ctx, r, repo, baseBranch)
	if err != nil {
		return Snapshot{}, err
	}
	project, err := rd.project()
	if err != nil {
		return Snapshot{}, err
	}
	project.Workflow = cmp.Or(workflows.FromLabels(labels), workflows.ForLabels(labels), picked, project.WorkflowFor(issueType), workflows.DefaultFor(issueType))

	// policy is the project-level configuration: the primary's when the issue
	// is made elsewhere.
	policy := project
	member := primary != "" && !strings.EqualFold(primary, repo)
	if member {
		prd, err := open(ctx, r, primary, primaryBranch)
		if err != nil {
			return Snapshot{}, err
		}
		if policy, err = prd.project(); err != nil {
			return Snapshot{}, err
		}
	}

	s := Snapshot{BaseSHA: rd.sha, IssueBudgetUSD: policy.Budgets.IssueUSD, EgressAllow: project.Egress.Allow, MergeMethod: policy.MergeMethod(),
		CILogs: policy.Merge.CILogs, MergeBatchSize: policy.Merge.Batch.MaxSize, MergeBatchWait: policy.BatchWait(), MergeApproval: policy.MergeApprovalRequired(nil)}
	raw, found, err := rd.read(config.ProtectedPathsFile)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", err)
	}
	var repoProtected []string
	if found {
		if repoProtected, err = config.ParseProtectedPaths(raw); err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
		}
	}
	s.ProtectedPaths = config.ProtectedPatterns(repoProtected)
	def, err := rd.definition(project.Workflow)
	if err != nil {
		return Snapshot{}, err
	}
	s.Workflow, s.Roles, s.Source = def.Workflow, def.Roles, def.Source
	// The suites a gate selects must exist, so a run never starts towards a
	// gate that finds none (D242).
	s.Suites = policy.Suites()
	if err := s.Workflow.CheckSuites(s.Suites); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
	}
	// The e2e test writer writes the project's end-to-end suite (D122), so
	// the project must say which suite that is.
	if _, writes := s.Roles[E2ETestWriterRole]; writes && policy.E2E == nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w: workflow %q runs the %s role, which needs the project's end-to-end suite: declare e2e.command in %s",
			ErrInvalid, s.Workflow.Name, E2ETestWriterRole, config.ProjectConfigPath)
	}
	// A preview gate deploys to the project's preview stage (D126), checked
	// against its driver now, so a run never starts towards a stage it
	// cannot use.
	if s.Workflow.HasGate(domain.GatePreview) && len(policy.Stages) > 0 && !member {
		if ds == nil {
			return Snapshot{}, errors.New("snapshot: the workflow has a preview gate, but no release drivers were given to find the preview stage")
		}
		if err := config.ValidateProjectStages(ctx, policy, ds); err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
		}
		if st, ok := config.PreviewStage(policy.Stages, ds); ok {
			s.PreviewStage = &st
		}
	}
	return s, nil
}

// E2ETestWriterRole is the role that writes a project's end-to-end tests (D122).
const E2ETestWriterRole = "e2e-test-writer"

// reader reads a repo's files at the commit its base branch pointed to when the
// snapshot was taken, so everything in one snapshot comes from one commit.
type reader struct {
	ctx  context.Context
	r    FileReader
	repo string
	sha  string
}

func open(ctx context.Context, r FileReader, repo, baseBranch string) (*reader, error) {
	sha, err := r.ResolveRef(ctx, repo, baseBranch)
	if err != nil {
		return nil, fmt.Errorf("snapshot: resolve %s@%s: %w", repo, baseBranch, err)
	}
	return &reader{ctx: ctx, r: r, repo: repo, sha: sha}, nil
}

func (rd *reader) read(p string) ([]byte, bool, error) {
	b, found, err := rd.r.FileAt(rd.ctx, rd.repo, p, rd.sha)
	if err != nil {
		return nil, false, fmt.Errorf("%w %s@%s: %w", errRead, p, rd.sha, err)
	}
	return b, found, nil
}

// project reads `.factory/config.yaml`; a repo without one has the defaults.
func (rd *reader) project() (config.Project, error) {
	raw, found, err := rd.read(config.ProjectConfigPath)
	if err != nil {
		return config.Project{}, fmt.Errorf("snapshot: %w", err)
	}
	var project config.Project
	if found {
		// The services limit is the platform's and is checked per pod.
		if project, err = config.ParseProject(raw, math.MaxInt); err != nil {
			return config.Project{}, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
		}
	}
	return project, nil
}

// roleLookup finds a role in the repo's .factory/roles/, else among the built-ins.
func (rd *reader) roleLookup() config.RoleLookup {
	return func(name string) (config.Role, error) {
		rolePath := path.Join(RolesDir, name+".yaml")
		raw, found, err := rd.read(rolePath)
		if err != nil {
			return config.Role{}, err
		}
		if !found {
			return roles.Get(name)
		}
		role, err := roles.Parse(raw, func(p string) ([]byte, error) {
			b, found, err := rd.read(path.Join(RolesDir, p))
			if err == nil && !found {
				err = fmt.Errorf("%s not found", path.Join(RolesDir, p))
			}
			return b, err
		})
		if err == nil && role.Name != name {
			err = fmt.Errorf("%s is named %q", rolePath, role.Name)
		}
		return role, err
	}
}

// RoleAt finds a role as commit sha of repo has it: in its .factory/roles/,
// else among the built-ins. The release agent's role is read this way at the
// release commit (D129). A role the repo must fix is ErrInvalid.
func RoleAt(ctx context.Context, r FileReader, repo, sha, name string) (config.Role, error) {
	rd := &reader{ctx: ctx, r: r, repo: repo, sha: sha}
	role, err := rd.roleLookup()(name)
	switch {
	case errors.Is(err, errRead):
		return config.Role{}, fmt.Errorf("snapshot: %w", err)
	case err != nil:
		return config.Role{}, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
	}
	return role, nil
}

// rolesResult tells a failed read (worth retrying) from roles the repo must fix.
func rolesResult(rs map[string]config.Role, err error) (map[string]config.Role, error) {
	if errors.Is(err, errRead) {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w: %w", ErrInvalid, err)
	}
	return rs, nil
}
