// Package activities holds the Temporal Activities of the factory's workflows:
// all of their I/O (store, Kubernetes, runner, gateway, GitHub). Every Activity
// is idempotent, because Temporal retries them. One Activity per file.
package activities

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/egress"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/images"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
)

// IssueRunInput is everything the run needs, snapshotted at start (invariant 4).
type IssueRunInput struct {
	IssueID            string
	IssueKey           string // e.g. gc-1
	Title              string
	Spec               string
	AcceptanceCriteria []string
	SourceURL          string // the GitHub issue
	SourceNumber       int
	// TrackerKey is the issue's key on its tracker ("FL-12" on Jira and Linear),
	// named in the change request so the tracker's own integration links it
	// (D233); empty on a git host, and filled in when the change request opens.
	TrackerKey string `json:",omitempty"`
	Repo       string // factory repo, also the GitHub owner/name in M1
	BaseBranch string
	// SpecFeedback is why a person sent the issue's last refined spec back, or
	// why the last refinement failed; only refinement passes it (D66).
	SpecFeedback string `json:",omitempty"`
	// Dependencies are the issues this one waits for, its own and its
	// ancestors', as they stood when the run started; only refinement passes
	// them, so the refiner writes the spec against what they deliver (M5.1).
	Dependencies []IssueDependency `json:",omitempty"`
	// PlanFeedback is why a person sent the epic's last breakdown back, and
	// PlanPrevious that breakdown as JSON, so the planner revises it; only
	// planning passes them (D178).
	PlanFeedback string `json:",omitempty"`
	PlanPrevious string `json:",omitempty"`
	// Children are the epic's issues that exist, so the planner plans what is
	// missing; only planning passes them (D178).
	Children []ExistingIssue `json:",omitempty"`
	// SplitRepos are the repositories the project links, in its order, when the
	// planning is of a story to split across them (D198); empty for the
	// breakdown of an epic. Only planning passes them.
	SplitRepos []string `json:",omitempty"`
	// EgressAllow are the hosts the project adds to the platform's egress
	// list, from its snapshot (D80); the run's agent, gate and build pods get
	// a token for them.
	EgressAllow []string `json:",omitempty"`
	// Labels are the issue's labels as the run started; some override the
	// project's settings (D92).
	Labels []string `json:",omitempty"`
	// Workflow is the workflow triage picked for the issue (D220, D269). It
	// sits in the selection between the labels and the project's setting;
	// nothing sets it before triage exists.
	Workflow string `json:",omitempty"`
	// TriageCandidates are the workflows triage chooses among, with the
	// descriptions it reads (D270); only triage passes them.
	TriageCandidates []domain.TriageCandidate `json:",omitempty"`
	// Type is the issue's type (epic, story, task or bug); it picks the
	// workflow when the project names one per type (D94).
	Type string `json:",omitempty"`
	// Flag is the feature flag the issue's change ships behind (D159); the
	// coder wraps the change in it and the reviewer checks the wrap.
	Flag string `json:",omitempty"`
	// Repos are the repositories the issue may change, in the project's declared
	// order (M15): every agent step works in all of them. Empty or one element
	// is a single-repository issue, which runs on Repo and BaseBranch alone.
	Repos []RepoRef `json:",omitempty"`
	// PrimaryRepo and PrimaryBaseBranch name the project's primary repository
	// when the issue is made in another one (D189, D195): the project's
	// settings (merge approval, budget, merge method, previews) are read from
	// there, the workflow and roles from Repo. Empty when Repo is the primary.
	PrimaryRepo       string `json:",omitempty"`
	PrimaryBaseBranch string `json:",omitempty"`
	// Joint is set when the issue is one member of a change set across the
	// sub-issues of a story (D199): its change request merges together with the
	// others' once every member is green, instead of alone. Snapshotted as the
	// run starts, like the rest of the input (invariant 4).
	Joint *JointInput `json:",omitempty"`
	// Released are the issues this one waits for the release of (`released`
	// dependencies, D191) with the version each came out as, for the coder to
	// move to (D199).
	Released []ReleasedInput `json:",omitempty"`
}

// JointInput says which change set across issues an issue belongs to (D199).
type JointInput struct {
	// StoryID is the story the sub-issues are under; with Members it names the
	// set's group, whatever round of it the issue is in.
	StoryID string
	// Members are the issue IDs of every member of the group, the issue's own
	// included, in merge order; the coordinator admits the set when each of
	// them has reached its merge queue step.
	Members []string
	// Position is where the issue's repository comes in the project's merge
	// order (D172); members merge in that order.
	Position int
	// Partners are the other members, for the coder to know what it merges with.
	Partners []JointPartner `json:",omitempty"`
}

// JointPartner is another member of the issue's change set, as the coder sees it.
type JointPartner struct {
	Key  string
	Repo string
}

// ReleasedInput is one dependency released before the issue starts: the
// repository whose version to move to, and the version, or the commit when no
// version was made.
type ReleasedInput struct {
	Key     string
	Title   string
	Repo    string `json:",omitempty"`
	Version string `json:",omitempty"`
	SHA     string `json:",omitempty"`
}

// RepoRef is one repository of a multi-repository issue.
type RepoRef struct {
	FullName   string // e.g. misarescu/Goodreads-Clone
	BaseBranch string
	// Primary marks the project's primary repository: Repo of IssueRunInput,
	// where the issue lives and whose results SessionResult reports at its top level.
	Primary bool `json:",omitempty"`
}

// ExistingIssue is an issue the epic being planned already has under it.
type ExistingIssue struct {
	Key    string
	Type   string
	Title  string
	Status string
}

// IssueDependency is an issue another one depends on, as refinement sees it.
type IssueDependency struct {
	Key    string
	Title  string
	Status string // the issue's status, e.g. merged or awaiting_human
	Spec   string // clipped
	// ChangeRequests are the dependency's change requests, newest first: where
	// its code is before it reaches the base branch.
	ChangeRequests []DependencyChange `json:",omitempty"`
}

// DependencyChange is one change request of a dependency.
type DependencyChange struct {
	URL    string
	Branch string
	Status string // open, merged or closed
}

// StartRunResult identifies the run and the agent step being executed: the
// single M1 step for IssueRun, one execution of an agent step for Interpret.
type StartRunResult struct {
	RunID     string
	StepRunID string
	Branch    string
	// ToolchainImage is the repo's toolchain image for the agent pod; empty
	// means the platform base image. The workflow sets it after StartRun, from
	// EnsureToolchainImage.
	ToolchainImage string
	// Step is the agent step from the workflow definition (Interpret). IssueRun
	// leaves it nil and gets the M2 step: the implement prompt and the platform's
	// model, budget and timeout.
	Step *AgentStep `json:",omitempty"`
	// Findings is what the run's investigation found, rendered; the change
	// request's description carries it (D94).
	Findings string `json:",omitempty"`
	// ReleaseID is set when the run is a release's (D129): the session runs
	// the release agent, spends from the release's budget and gets the task
	// PrepareReleaseSession wrote.
	ReleaseID string `json:",omitempty"`
	// VerifyRunID is set when the run is a Verify run's (M20, D249): the session
	// runs the verifier, spends from the Verify run's budget, gets the task
	// PrepareVerifySession wrote, and has the verify tools.
	VerifyRunID string `json:",omitempty"`
}

// AgentStep is one execution of a definition's agent step, resolved by the
// workflow from its snapshot.
type AgentStep struct {
	StepID       string // e.g. implement
	Role         string
	RoleVersion  int
	SystemPrompt string
	// Model is the gateway's model name; empty means the platform's.
	Model string
	// Harness runs the step (claude-code, opencode, pi, codex); empty means claude-code,
	// as for steps recorded before the field existed.
	Harness   string  `json:",omitempty"`
	BudgetUSD float64 // 0: the platform's
	// IssueBudgetUSD caps all of the issue's sessions together; 0: the
	// platform's (D53).
	IssueBudgetUSD float64       `json:",omitempty"`
	Timeout        time.Duration // 0: the platform's session timeout
	Inputs         []string
	// Feedback is what the gate that looped back to this step found, when the
	// step takes the feedback input.
	Feedback string
	// Findings is what an earlier investigating step found, rendered, when
	// the step takes the findings input (D94).
	Findings string `json:",omitempty"`
	// Size is the pod size the project set for the step's role, from the run's
	// snapshot (M21, D276); nil means the chart's size for the pod type.
	Size *sizing.Size `json:",omitempty"`
	// Alongside are the roles of the other writers of the step's group,
	// which work on the issue at the same time on their own branches (D122).
	Alongside []string `json:",omitempty"`
	// AllowedTools are the role's harness-neutral tools; empty means all.
	AllowedTools []string `json:",omitempty"`
	// Contract is the role's output contract, e.g. review-verdict. A step with
	// a contract reviews: its workspace is read-only and its final message is
	// the result.
	Contract string `json:",omitempty"`
	// AskHuman offers the agent the ask-human tool; the workflow sets it only
	// when it relays answers to the session (D55).
	AskHuman bool `json:",omitempty"`
	// OpenIssue offers the agent the open-issue tool (D177); the workflow sets
	// it when the step's role asks for it, and the control plane writes what
	// the agent opens.
	OpenIssue bool `json:",omitempty"`
	// FactoryDriver offers the agent the factory-driver MCP server (M17, D211):
	// the release agent's sessions set it from their role, and the control plane
	// answers the agent's calls, scoped to the session's project and release.
	FactoryDriver bool `json:",omitempty"`
	// Verify offers the agent the verify MCP server (M20, D246): record_evidence
	// and open_findings. A Verify run's session sets it from the verifier role;
	// the runner side and the control plane's answers are D249.
	Verify bool `json:",omitempty"`
	// Heads are, for an issue across several repositories (M15, D175), the
	// commit this run has pushed to each repository's agent branch so far, in
	// the order of IssueRunInput.Repos; "" is a repository this run has not
	// pushed to. A session that ends on a commit of an earlier run is then a
	// retried run's work (D82), and one that ends on a head of this run is not.
	Heads []string `json:",omitempty"`
	// Merged marks, in the same order, the repositories whose change request
	// merged: a reviewer's prompt leaves their diffs out. Nil while none has.
	Merged []bool `json:",omitempty"`
	// Diffs is, for a read-only reviewer of an issue across several
	// repositories, the change in each: the reviewer cannot run git in each
	// repository's directory, so the session's prompt carries the diffs. The
	// activity fills it; the workflow does not.
	Diffs []RepoDiff `json:",omitempty"`
}

// RepoDiff is the change an issue's branch holds in one repository.
type RepoDiff struct {
	Dir        string
	Repo       string
	BaseBranch string
	// Diff is the unified diff of the changed files, cut to a size a prompt holds.
	Diff string
	// Cut says part of the change is not in Diff.
	Cut bool `json:",omitempty"`
}

// Review is one reviewer branch's session, for an agent-verdict gate.
type Review struct {
	StepID    string
	Role      string
	StepRunID string
	CommitSHA string // the commit the reviewer checked out
	Result    string // the reviewer's final message, which should be the verdict
}

// VerdictGateRequest is one execution of an agent-verdict gate.
type VerdictGateRequest struct {
	RunID     string
	StepRunID string
	StepID    string
	Require   string // all, any or majority
	Policy    domain.GatePolicy
	CommitSHA string // the commit under review
	Reviews   []Review
}

// StepStart identifies one execution of a step; StartStep creates its StepRun.
type StepStart struct {
	RunID   string
	StepID  string
	Kind    domain.StepKind
	Attempt int // 1 for the first execution, +1 per loop back
}

// StepEnd records how a step's execution ended.
type StepEnd struct {
	StepRunID string
	Succeeded bool
	// Canceled ends the step as canceled, not failed: it was stopped because
	// what it was for no longer needed it (D212).
	Canceled bool `json:",omitempty"`
}

// GateRequest is one execution of a definition's command gate.
type GateRequest struct {
	RunID     string
	StepRunID string
	StepID    string
	Commands  []string
	Timeout   time.Duration // 0: the platform's gate deadline
	Branch    string
	CommitSHA string
	// ExpectFail: the gate passes when a command fails (D95).
	ExpectFail bool `json:",omitempty"`
	// Repos, for an issue across several repositories (M15, D175), are the
	// repositories the gate checks, each at its own commit and in its own
	// toolchain image, all at the same time; Branch and CommitSHA are then
	// unused. The result is one verdict over all of them.
	Repos []GateRepo `json:",omitempty"`
	// Suites, for a gate that selects named suites (M20, D243), are the suites
	// it selected, each for one repository, with those the changed paths do not
	// call for marked skipped. They replace Commands: the gate runs the commands
	// of the suites that are not skipped, each command tagged with its suite.
	Suites []SuiteRun `json:",omitempty"`
	// BaseSHA, for a benchmark gate (M21, D272), is the commit the pod also
	// checks out, beside CommitSHA, to measure the base. Commands then hold the
	// benchmark's script, and Suites only name the services it needs.
	BaseSHA string `json:",omitempty"`
}

// GateRepo is one repository a command gate checks.
type GateRepo struct {
	Repo       string
	BaseBranch string
	Branch     string
	CommitSHA  string
}

// AgentPod is a launched agent pod.
type AgentPod struct {
	Name string
	IP   string
}

// SessionResult is the runner's done event, as the workflow needs it.
type SessionResult struct {
	Status    string // succeeded | failed | aborted | timeout
	Reason    string
	Result    string // the agent's final message
	Branch    string
	CommitSHA string
	Pushed    bool
	// BudgetUsed says the session's key spent its whole cap, whatever the
	// session's status: the model could do no more (D53). A Verify run ends
	// inconclusive on it (D249).
	BudgetUsed bool `json:",omitempty"`
	// Repos is each repository's outcome of a session that worked in several
	// (M15), in the order of IssueRunInput.Repos. Branch, CommitSHA and Pushed
	// above are then the primary repository's. Empty for a single repository.
	Repos []RepoSessionResult `json:",omitempty"`
}

// RepoSessionResult is a session's outcome in one repository.
type RepoSessionResult struct {
	Repo      string
	Branch    string
	CommitSHA string
	Pushed    bool
}

// FinishInput records a run's outcome.
type FinishInput struct {
	IssueID   string
	RunID     string
	StepRunID string
	Succeeded bool
	Reason    string
	// AgentSucceeded marks the agent step succeeded even though the run failed,
	// e.g. when a later gate failed (M2). Runs from before it leave it false.
	AgentSucceeded bool
	// Merged means the merge queue merged the run's change request (D88): the
	// issue becomes merged rather than waiting for a person.
	Merged bool `json:",omitempty"`
	// Delegated means the run proposed a plan for the issue's sub-issues
	// (plan.propose, D274) and ends there: the issue goes back to ready, a parent
	// waiting for its children rather than an issue awaiting a person.
	Delegated bool `json:",omitempty"`
	// Done means the run ended with its report posted on the issue's tracker
	// issue and no change request (M21, D271): the issue becomes done.
	Done bool `json:",omitempty"`
}

// AgentConfig describes how agent steps run.
type AgentConfig struct {
	Namespace   string
	RunnerImage string
	// VerifierImage is the runner image with a headless browser (D248): the
	// default image of Verify runs, which may append a layer to it (D217).
	VerifierImage  string
	RuntimeClass   string
	ServiceAccount string
	EgressProxyURL string
	NoProxy        []string
	// NodeSelector keeps agent, gate and branch update pods on the agent pool (D100).
	NodeSelector map[string]string
	// Tolerations let them onto that pool when it is tainted to keep other pods off (D101).
	Tolerations []corev1.Toleration
	// GuestMemoryHeadroom is VM memory beyond each pod's container limits,
	// for the guest kernel and agent (D103); zero adds none.
	GuestMemoryHeadroom resource.Quantity
	Limits              corev1.ResourceList
	WorkspaceSize       resource.Quantity
	PodDeadline         time.Duration
	GitProxyURL         string // as agents reach it, e.g. http://frankie-controlplane.frankie.svc:8081
	GatewayURL          string // as agents reach it, e.g. http://frankie-llm-gateway.frankie.svc:4000
	Model               string
	// IssueBudgetUSD is the default cap on all of an issue's sessions
	// together; projects may set their own (D53).
	IssueBudgetUSD float64
	BudgetUSD      float64
	SessionTimeout time.Duration
	IdleTimeout    time.Duration
	AuthorName     string
	AuthorEmail    string
	// Env is set in agent and gate pods, e.g. GOPROXY for the in-cluster Go
	// module proxy (D37).
	Env map[string]string
	// CPURequest and ReviewerCPURequest are what an agent pod, or a read-only
	// one (a reviewer or the refiner), requests of its CPU limit; zero means
	// the limit (D77).
	CPURequest         resource.Quantity
	ReviewerCPURequest resource.Quantity
	// ReviewerMemory is the memory limit of a read-only step's pod (a reviewer
	// or the refiner); zero means the coder's (D104).
	ReviewerMemory resource.Quantity
	// VerifierMemory and VerifierCPURequest size a Verify session's pod, which
	// runs a browser: zero means the coder's memory limit and CPU request (D249).
	VerifierMemory     resource.Quantity
	VerifierCPURequest resource.Quantity
}

// GateConfig describes how command gates run (docs/spec/03). They share the
// agents' namespace, runtime class, service account and egress proxy.
type GateConfig struct {
	Commands      []string // default: mise run lint, mise run test
	Limits        corev1.ResourceList
	CPURequest    resource.Quantity // zero means the CPU limit (D77)
	WorkspaceSize resource.Quantity
	Deadline      time.Duration
}

// DefaultGateCommands are the M2 command gate: generic across repos because the
// repo's mise.toml defines what lint and test mean (docs/spec/05).
var DefaultGateCommands = []string{"mise run lint", "mise run test"}

// GuardRequest asks which changes between two commits need a human
// (invariant 6): BaseSHA is where the run started, HeadSHA its last push.
type GuardRequest struct {
	BaseSHA  string
	HeadSHA  string
	Patterns []string // protected-path patterns from the snapshot
	// Repos, for an issue across several repositories (M15, D175), are the
	// changed repositories, each judged against its own patterns; the fields
	// above are then unused and the report's paths are prefixed with the
	// repository's directory.
	Repos []GuardRepo `json:",omitempty"`
}

// GuardRepo is the change the run pushed to one repository.
type GuardRepo struct {
	Repo     string
	BaseSHA  string // where the run started in this repository
	HeadSHA  string
	Patterns []string
}

// HumanGateRequest opens a human gate: the decision a person is asked for.
type HumanGateRequest struct {
	RunID            string
	StepRunID        string
	StepID           string
	Reason           string // what is asked, shown in the approvals inbox
	CommitSHA        string
	ChangeRequestURL string
	ExpiresAt        time.Time
	// CanRequestChanges offers sending the change back to the coder (D92).
	CanRequestChanges bool `json:",omitempty"`
}

// HumanGateClose records how a human gate ended.
type HumanGateClose struct {
	StepRunID string
	Status    domain.ApprovalStatus // approved, rejected or timed_out
	By        string
	Comment   string
}

// GateOutcome is a command gate's verdict as the workflow needs it.
type GateOutcome struct {
	StepRunID string
	Passed    bool
	Summary   string // e.g. "mise run test exited 1"
	// Feedback tells the agent a loop goes back to what failed: the failed
	// commands with the tail of their output, or the reviewers' findings.
	Feedback string `json:",omitempty"`
	// Inconclusive means the gate could not judge the change (a reviewer
	// returned no valid verdict); looping back to the coder would not help.
	Inconclusive bool `json:",omitempty"`
}

// Activities do the workflow's I/O. Every Activity is idempotent.
type Activities struct {
	Store   *store.Store
	Kube    kubernetes.Interface
	Gateway *gateway.Client
	Signer  *gitproxy.Signer
	// GitHub is the git host provider (GitHub, GitLab, or Bitbucket via connectors/router).
	GitHub connectors.Provider
	// Trackers finds each project's issue tracker (D230): where release bug
	// issues are opened.
	Trackers tracker.Resolver
	// Egress signs the egress tokens that give a run's pods its project's
	// hosts (D80); nil leaves pods on the platform's list.
	Egress *egress.Signer
	// Toolchain builds and finds toolchain images (D30); nil disables them and
	// agent pods run in the platform base image.
	Toolchain *images.Ensurer
	Agent     AgentConfig
	// Providers are the model providers as they are when a session starts, so
	// the runner can configure a harness to speak the API a model is served
	// with (D48, D166). Nil leaves the API to the harness.
	Providers config.ProviderSource
	Gate      GateConfig
	Services  ServicesConfig
	Log       *slog.Logger
	// RunnerAddr is where an agent pod's runner listens; nil means the pod IP
	// on sandbox.RunnerPort. Tests point it at a fake runner.
	RunnerAddr func(pod AgentPod) string
	// SpendSettle is how long to wait between reads of a session's spend
	// while the gateway writes it; default 3s (D53).
	SpendSettle time.Duration
	// SessionPodCheck is how often a session checks that its agent pod still
	// runs; default 15s (D102).
	SessionPodCheck time.Duration
	// Queue starts and signals the merge queue workflows (D88) and the release
	// workflows (D114), on TaskQueue.
	Queue     QueueStarter
	TaskQueue string
	// Rollouts starts a flag's rollout workflow (D161); nil starts none.
	Rollouts RolloutStarter
	// Drivers are the release drivers stages name (D112); nil has none, so a
	// project's stages are invalid until its drivers exist.
	Drivers *drivers.Registry
	// Verifier checks a stage once it runs a release (verify: e2e-suite);
	// nil makes stages that verify invalid.
	Verifier Verifier
	// VerifyStarter starts the Verify runs of a stage's afterRelease targets
	// (M20, D250) and, when it is also an activities.VerifyCreator, makes the
	// proof run of verify.prove (D251); nil starts none.
	VerifyStarter VerifyStarter
	// Release times the release stages (D114).
	Release ReleaseConfig
	// IntakeLabel is the label intake syncs issues by; the bug issue a failed
	// release opens carries it (D115).
	IntakeLabel string
	// IssueWriter writes the follow-up issues agents open (D177); nil refuses
	// them, and the agent is told so.
	IssueWriter IssueWriter
	// PlanWriter writes a planner's breakdown at once when the project's
	// planApproval is auto (D273); nil leaves every plan to a person.
	PlanWriter PlanWriter
	// FactoryDriver answers the calls agents make to the factory-driver MCP
	// server (M17, D211); nil refuses them, and the agent is told so.
	FactoryDriver FactoryDriver
	// Objects keeps the evidence of Verify runs (M20, D216); nil keeps none, and
	// the agent is told so when it tries to save any.
	Objects objectstore.Store
	// Secrets opens the sealed credentials of a Verify run's target (D247); nil
	// leaves the session without any.
	Secrets SecretOpener
	// PublicURL is the web UI's origin; the preview check's commit status
	// links to its run there (D158). Empty links to the preview instead.
	PublicURL string
	// Hints, when set, cuts the wait for a commit's CI short when the provider
	// reports a CI change (D155); nil leaves the wait to its poll interval.
	Hints *hints.Bus
}

// ReleaseConfig times a release's stages.
type ReleaseConfig struct {
	// StageTimeout bounds waiting for a stage to run a release; default 15m.
	StageTimeout time.Duration
	// PollInterval is how often a driver is asked whether its stage runs the
	// release; default 10s.
	PollInterval time.Duration
	// PreviewTimeout bounds waiting for a preview to run a change request's
	// head; default 10m. RoomTimeout bounds waiting for room for a preview;
	// default 30m (D126).
	PreviewTimeout, RoomTimeout time.Duration
	// AgentBudgetUSD caps what a release's agent sessions spend together;
	// default 1 (D129).
	AgentBudgetUSD float64
}

func (c ReleaseConfig) previewTimeout() time.Duration {
	return cmp.Or(c.PreviewTimeout, 10*time.Minute)
}

func (c ReleaseConfig) roomTimeout() time.Duration { return cmp.Or(c.RoomTimeout, 30*time.Minute) }

func (c ReleaseConfig) stageTimeout() time.Duration {
	if c.StageTimeout > 0 {
		return c.StageTimeout
	}
	return 15 * time.Minute
}

func (c ReleaseConfig) pollInterval() time.Duration {
	if c.PollInterval > 0 {
		return c.PollInterval
	}
	return 10 * time.Second
}

// driverRegistry returns the release drivers, none when unconfigured.
func (a *Activities) driverRegistry() *drivers.Registry {
	if a.Drivers != nil {
		return a.Drivers
	}
	r, _ := drivers.NewRegistry()
	return r
}

// hardcodedWorkflow is the snapshot recorded on M1 runs (invariant 4).
var hardcodedWorkflow = json.RawMessage(`{"name":"m1-issue-run","version":"1","steps":[{"id":"implement","kind":"agent"},{"id":"open-change-request","kind":"action"}]}`)
