package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"

	"github.com/misarescu/frankie/internal/config"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/drivers/argocd"
	"github.com/misarescu/frankie/internal/drivers/flagd"
	"github.com/misarescu/frankie/internal/drivers/flux"
	"github.com/misarescu/frankie/internal/drivers/gitreleases"
	"github.com/misarescu/frankie/internal/drivers/registry"
	"github.com/misarescu/frankie/internal/egress"
	"github.com/misarescu/frankie/internal/factorydriver"
	"github.com/misarescu/frankie/internal/flagcleanup"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/images"
	"github.com/misarescu/frankie/internal/intake"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/mergequeue"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/previewenv"
	"github.com/misarescu/frankie/internal/scheduler"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/snapshot"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// ensureProjects creates a project per configured repo (idempotent; used only
// when running without a credentials key in legacy tests).
func ensureProjects(ctx context.Context, st *store.Store, repos []RepoConfig) ([]intake.Project, error) {
	out := make([]intake.Project, 0, len(repos))
	for _, r := range repos {
		p, err := st.GetProjectByName(ctx, r.Name)
		if errors.Is(err, store.ErrNotFound) {
			p, err = st.CreateProject(ctx, r.Name, r.KeyPrefix)
		}
		if err != nil {
			return nil, fmt.Errorf("controlplane: project %s: %w", r.Name, err)
		}
		if r.KeyPrefix != "" && p.KeyPrefix != r.KeyPrefix {
			return nil, fmt.Errorf("controlplane: project %s has key prefix %q, config says %q (prefixes never change)", r.Name, p.KeyPrefix, r.KeyPrefix)
		}
		out = append(out, intake.Project{ID: p.ID, Repo: r.Name, BaseBranch: r.BaseBranch})
	}
	return out, nil
}

// temporalStarter starts one workflow per issue: the ID is stable, so a start
// while a run is in flight returns the existing one.
type temporalStarter struct {
	c      client.Client
	files  snapshot.FileReader
	models Models
	// egressAllowed says whether projects may add egress hosts (D80).
	egressAllowed bool
	// drivers are the release drivers, which tell a project's preview stage
	// from its release stages (D126).
	drivers config.StageDrivers
	// sizes and podMax give a run the pod sizes its project sets per role,
	// held to the platform's cap (M21, D276); nil sizes sets none.
	sizes  roleSizes
	podMax sizing.Cap
}

// roleSizes reads the pod sizes of the project an issue is in.
type roleSizes interface {
	RoleSizesForIssue(ctx context.Context, issueID uuid.UUID) (map[string]sizing.Size, error)
}

// withRoleSizes puts the project's pod sizes per role in an Interpret run's
// snapshot (invariant 4); another workflow's input is left as it is.
func withRoleSizes(ctx context.Context, arg any, src roleSizes, issueID string, podMax sizing.Cap) (any, error) {
	in, ok := arg.(workflow.InterpretInput)
	if !ok {
		return arg, nil
	}
	snap, err := snapshotRoleSizes(ctx, in.Snapshot, src, issueID, podMax)
	if err != nil {
		return nil, err
	}
	in.Snapshot = snap
	return in, nil
}

// snapshotRoleSizes puts the pod sizes the issue's project sets per role in a
// snapshot as its run starts (invariant 4), each held to the cap in case it was
// lowered since the size was saved (D276). Every workflow whose agent steps run
// a project's roles takes them: Interpret, Triage, Refine and Plan (M21). A
// snapshot that failed has none to give, and neither has a starter without a
// size source.
func snapshotRoleSizes(ctx context.Context, snap snapshot.Snapshot, src roleSizes, issueID string, podMax sizing.Cap) (snapshot.Snapshot, error) {
	if src == nil || snap.Error != "" {
		return snap, nil
	}
	id, err := uuid.Parse(issueID)
	if err != nil {
		return snap, nil
	}
	set, err := src.RoleSizesForIssue(ctx, id)
	if err != nil {
		return snapshot.Snapshot{}, fmt.Errorf("read role sizes: %w", err)
	}
	if len(set) == 0 {
		return snap, nil
	}
	snap.RoleSizes = make(map[string]sizing.Size, len(set))
	for role, size := range set {
		if clamped, ok := size.Clamp(podMax); ok {
			snap.RoleSizes[role] = clamped
		}
	}
	return snap, nil
}

// schedulerInterval is how often the scheduler looks for issues to start.
const schedulerInterval = 5 * time.Second

func (t temporalStarter) StartIssueRun(ctx context.Context, in activities.IssueRunInput) error {
	if in.SourceNumber == 0 {
		in.SourceNumber = closedSourceNumber(in) // the change request then closes the source issue
	}
	wf, arg, err := chooseWorkflow(ctx, t.files, t.models, t.egressAllowed, t.drivers, in)
	if err != nil {
		return err
	}
	if arg, err = withRoleSizes(ctx, arg, t.sizes, in.IssueID, t.podMax); err != nil {
		return err
	}
	_, err = t.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       "issue-" + in.IssueKey,
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, wf, arg)
	return err
}

// closedSourceNumber is the number of the source issue the run's change request
// closes: the issue's own, when the change request is opened in the repository
// the issue lives in. A change request in another repository (D189) names no
// issue number, which would be that repository's; Frankie closes the issue
// itself when the issue is done (D71). 0 is none.
func closedSourceNumber(in activities.IssueRunInput) int {
	// A Jira or Linear issue ("jira:<id>", "linear:<id>") is completed by
	// Frankie, never by a magic word (D233).
	if strings.HasPrefix(in.SourceURL, "jira:") || strings.HasPrefix(in.SourceURL, "linear:") {
		return 0
	}
	repo, n, ok := connectors.ParseIssueRef(in.SourceURL)
	if !ok || !strings.EqualFold(repo, in.Repo) {
		return 0
	}
	return n
}

// previewEnvStarter runs the PreviewEnvironment workflow of a preview (M20.1,
// D262). A workflow running under the ID is left as it is; one that finished
// is started again.
type previewEnvStarter struct{ c client.Client }

func (s previewEnvStarter) StartPreviewEnvironment(ctx context.Context, workflowID string, in activities.PreviewEnvironmentInput) error {
	_, err := s.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       workflowID,
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_FAIL,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflow.PreviewEnvironment, in)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return nil
	}
	return err
}

// CancelPreviewEnvironment asks a deployment to stop and says whether the
// workflow is still open: it finishes the Activity it is in first, and a
// removal must not start before it closed.
func (s previewEnvStarter) CancelPreviewEnvironment(ctx context.Context, workflowID string) (bool, error) {
	err := s.c.CancelWorkflow(ctx, workflowID, "")
	var notFound *serviceerror.NotFound
	var already *serviceerror.CancellationAlreadyRequested
	switch {
	case errors.As(err, &notFound):
		return false, nil
	case err != nil && !errors.As(err, &already):
		return false, err
	}
	desc, err := s.c.DescribeWorkflow(ctx, workflowID, "")
	if errors.As(err, &notFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return desc.RawResponse.GetWorkflowExecutionInfo().GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, nil
}

// flagRolloutStarter starts the FlagRollout workflow of a flag (D161). The ID
// names the flag, so a flag has one rollout at a time; a finished one is
// started again to resume the rollout.
type flagRolloutStarter struct{ c client.Client }

func (s flagRolloutStarter) StartFlagRollout(ctx context.Context, in activities.FlagRolloutInput) error {
	_, err := s.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       activities.FlagRolloutWorkflowID(in.Project, in.Key),
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_FAIL,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflow.FlagRollout, in)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return activities.ErrRolloutRunning
	}
	return err
}

// StartRefinement starts the issue's refinement (D66) with its snapshot. An
// invalid configuration still starts Refine, which records the reason on the
// issue; a failure to read the repo returns an error, and the scheduler tries again.
func (t temporalStarter) StartRefinement(ctx context.Context, in activities.IssueRunInput) error {
	snap, err := snapshot.ResolveRefinement(ctx, t.files, in.Repo, in.BaseBranch)
	if errors.Is(err, snapshot.ErrInvalid) {
		snap, err = snapshot.Snapshot{Error: err.Error()}, nil
	}
	if err != nil {
		return err
	}
	snap, in = withEgress(snap, in, t.egressAllowed)
	if snap, err = snapshotRoleSizes(ctx, snap, t.sizes, in.IssueID, t.podMax); err != nil {
		return err
	}
	_, err = t.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       "refine-" + in.IssueKey,
		TaskQueue:                workflow.TaskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflow.Refine, workflow.RefineInput{Issue: in, Snapshot: snap})
	return err
}

// chooseWorkflow snapshots what the issue's run will execute (invariant 4) and
// runs it with Interpret: the project's workflow, or the default one. An invalid
// or not yet runnable configuration, or one naming models the gateway does not
// serve, still starts Interpret, which fails the run with the reason so it
// shows up on the run. A failure to read the repo returns an error, and intake
// tries again on its next poll. IssueRun is no longer started; it stays
// registered until its runs drain.
func chooseWorkflow(ctx context.Context, files snapshot.FileReader, models Models, egressAllowed bool, ds config.StageDrivers, in activities.IssueRunInput) (any, any, error) {
	snap, err := snapshot.ResolveForRepository(ctx, files, in.Repo, in.BaseBranch, in.PrimaryRepo, in.PrimaryBaseBranch, in.Type, in.Labels, in.Workflow, ds)
	if err == nil && len(in.Repos) > 1 {
		// Each repository's base commit, protected paths and egress hosts
		// are fixed now too (M15, D175); the definition is the primary's.
		members := make([]snapshot.MemberRepo, len(in.Repos))
		for i, r := range in.Repos {
			members[i] = snapshot.MemberRepo{Repo: r.FullName, BaseBranch: r.BaseBranch, Primary: r.Primary}
		}
		snap, err = snap.WithMembers(ctx, files, members)
	} else if err == nil {
		// A suite may name only the project's repository (D242).
		err = snap.CheckSuiteRepos([]string{cmp.Or(in.PrimaryRepo, in.Repo)})
	}
	var served config.Providers
	if models.Providers != nil && err == nil {
		// Read as the run starts, so a provider added in the UI serves it (D166).
		if served, err = models.Providers.Providers(ctx); err != nil {
			return nil, nil, fmt.Errorf("read model providers: %w", err)
		}
	}
	switch {
	case errors.Is(err, snapshot.ErrInvalid):
		snap = snapshot.Snapshot{Error: err.Error()}
	case err != nil:
		return nil, nil, err
	default:
		snap.MergeApproval = config.MergeApprovalWithLabels(snap.MergeApproval, in.Labels)
		if err := workflow.CheckSupported(snap.Workflow); err != nil {
			snap = snapshot.Snapshot{Error: "the interpreter cannot run this yet: " + err.Error()}
		} else if err := config.CheckModels(snap.Workflow, snap.Roles, models.Default, served); err != nil {
			snap = snapshot.Snapshot{Error: "the platform does not serve this workflow's models: " + err.Error()}
		}
	}
	snap, in = withEgress(snap, in, egressAllowed)
	return workflow.Interpret, workflow.InterpretInput{Issue: in, Snapshot: snap}, nil
}

// withEgress hands the run's activities the hosts its project adds to the
// egress list (D80), or fails the run with the reason when this deployment
// does not let projects add any.
//
// An issue across several repositories (M15, D175) gets the project's hosts
// and those each member's own `egress.allow` names, for every pod of the run.
func withEgress(snap snapshot.Snapshot, in activities.IssueRunInput, allowed bool) (snapshot.Snapshot, activities.IssueRunInput) {
	if snap.Error != "" {
		return snap, in
	}
	hosts := slices.Clone(snap.EgressAllow)
	for _, m := range snap.Members {
		for _, h := range m.EgressAllow {
			if !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
	}
	if len(hosts) == 0 {
		return snap, in
	}
	if !allowed {
		return snapshot.Snapshot{Error: "the project adds egress hosts (egress.allow in " + config.ProjectConfigPath +
			"), which this deployment does not allow (egressProxy.projectAllow)"}, in
	}
	in.EgressAllow = hosts
	return snap, in
}

// startWorkflows connects to Temporal, runs the worker and the intake loop. It
// returns the client, which the API uses to signal human gate decisions.
func startWorkflows(ctx context.Context, cfg Config, st *store.Store, signer *gitproxy.Signer, prov *router.Router, hintBus *hints.Bus, creds drivers.Credentials, trackers tracker.Resolver, objects objectstore.Store, box *secrets.Box, log *slog.Logger) (client.Client, func(), error) {
	if cfg.Kube == nil {
		return nil, nil, errors.New("controlplane: workflows need Kubernetes access to launch agent pods")
	}
	gw, err := gateway.New(cfg.GatewayAdminURL, cfg.GatewayMasterKey)
	if err != nil {
		return nil, nil, err
	}
	var c client.Client
	deadline := time.Now().Add(max(cfg.DBWait, 2*time.Minute))
	for {
		c, err = client.Dial(client.Options{HostPort: cfg.TemporalAddress, Namespace: cfg.TemporalNamespace,
			Logger: tlog.NewStructuredLogger(log.With("component", "temporal"))})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, nil, fmt.Errorf("controlplane: temporal not reachable: %w", err)
		}
		log.Info("waiting for temporal", "error", err)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	var toolchain *images.Ensurer
	if cfg.Toolchain.Enabled() {
		registry := images.HTTPRegistry{BaseURL: cfg.Toolchain.RegistryURL, Client: &http.Client{Timeout: 15 * time.Second}}
		heartbeat := func(ctx context.Context, details ...any) { activity.RecordHeartbeat(ctx, details...) }
		toolchain = &images.Ensurer{
			Registry:    registry,
			Digests:     store.ToolchainDigests{Store: st},
			Builder:     images.KubeBuilder{Kube: cfg.Kube, Config: cfg.Toolchain.Build, Heartbeat: heartbeat},
			PullHost:    cfg.Toolchain.PullHost,
			Maintenance: &images.Maintenance{},
			Heartbeat:   heartbeat,
		}
		if c := cfg.Toolchain.Collect; c.Interval > 0 {
			collector := &images.Collector{
				Catalog: registry, Records: toolchainRecords{store.ToolchainDigests{Store: st}},
				Host: images.KubeRegistryHost{Kube: cfg.Kube, Namespace: c.RegistryNamespace, Deployment: c.RegistryDeployment,
					BuildNamespace: cfg.Toolchain.Build.Namespace},
				Maintenance: toolchain.Maintenance, Base: cfg.Agent.RunnerImage,
				Keep: c.Keep, MinAge: c.MinAge, Interval: c.Interval, Log: log.With("component", "registry-collector"),
			}
			go collector.Run(ctx)
			log.Info("registry collection", "interval", c.Interval, "keep", c.Keep, "minAge", c.MinAge)
		}
	}
	// On shutdown, give running Activities time to finish before the pod exits
	// (terminationGracePeriodSeconds in the chart is longer).
	w := worker.New(c, workflow.TaskQueue, worker.Options{WorkerStopTimeout: 30 * time.Second})
	w.RegisterWorkflow(workflow.IssueRun)
	w.RegisterWorkflow(workflow.Interpret)
	w.RegisterWorkflow(workflow.Refine)
	w.RegisterWorkflow(workflow.Plan)
	w.RegisterWorkflow(workflow.Triage)
	w.RegisterWorkflow(workflow.RevertIssue)
	w.RegisterWorkflow(workflow.MergeQueue)
	w.RegisterWorkflow(workflow.ChangeSets)
	w.RegisterWorkflow(workflow.Release)
	w.RegisterWorkflow(workflow.PreviewCheck) // kept for the histories of checks that ran before D262
	w.RegisterWorkflow(workflow.PreviewEnvironment)
	w.RegisterWorkflow(workflow.FlagRollout)
	w.RegisterWorkflow(workflow.VerifyRun)
	var egressSigner *egress.Signer
	if cfg.EgressProjectAllow {
		if egressSigner, err = egress.NewSigner(cfg.EgressKey); err != nil {
			return nil, nil, fmt.Errorf("controlplane: egress key: %w", err)
		}
	}
	planIssueWriter := &issuewrite.Writer{Trackers: trackers, Store: st, Label: cfg.IntakeLabel}
	acts := &activities.Activities{Store: st, Kube: cfg.Kube, Gateway: gw, Signer: signer, GitHub: prov, Trackers: trackers, Toolchain: toolchain, Agent: cfg.Agent, Gate: cfg.Gate, Services: cfg.Services, Providers: cfg.Models.Providers,
		Egress: egressSigner, Queue: c, Rollouts: flagRolloutStarter{c: c}, TaskQueue: workflow.TaskQueue, IntakeLabel: cfg.IntakeLabel,
		IssueWriter: planIssueWriter, PlanWriter: planIssueWriter, FactoryDriver: &factorydriver.Driver{Store: st}, PublicURL: cfg.Auth.PublicURL, Hints: hintBus, Log: log.With("component", "activities")}
	// Stages that verify with e2e-suite run the project's suite in a gate pod (D116).
	acts.Verifier = activities.SuiteVerifier{A: acts}
	// A release that passed a stage starts the Verify runs of its afterRelease
	// targets (D250).
	acts.VerifyStarter = &VerifyStarter{Store: st, Files: prov, Client: c}
	// A Verify run keeps its evidence in the object store, nil when the
	// deployment has none, and opens its target's credentials with the
	// credentials key (D249); without the key a target with credentials fails
	// for good.
	acts.Objects = objects
	if box != nil {
		acts.Secrets = box
	}
	// Release drivers run in-process (D109): flux commits to a stage's GitOps
	// repository with the provider credential (D117), flux-preview to a
	// preview stage's ResourceSet inputs (D124, D125), and flagd to a flag
	// file there (D160), and github-releases and gitlab-releases tag a
	// repository's commit and publish its Release (D185, D196, D210). argocd
	// commits like flux and reads Argo CD (D208), and registry copies an image
	// by digest to a published repository (D209), each with the credential a
	// stage names (D207); creds is nil without the credentials key, which
	// makes a stage naming one fail for good (drivers.Lookup).
	rel := releaseRepo{Provider: prov}
	if acts.Drivers, err = drivers.NewRegistry(flux.New(prov, nil), argocd.New(prov, creds, nil), flux.NewPreview(prov, nil), flagd.New(prov, nil),
		gitreleases.NewGitHub(rel), gitreleases.NewGitLab(rel), registry.New(creds, nil)); err != nil {
		return nil, nil, fmt.Errorf("controlplane: release drivers: %w", err)
	}
	w.RegisterActivity(acts)
	if err := w.Start(); err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("controlplane: worker: %w", err)
	}
	log.Info("temporal worker started", "address", cfg.TemporalAddress, "taskQueue", workflow.TaskQueue)

	mw := &mergequeue.Watcher{Store: st, Source: prov, Interval: max(cfg.PollInterval, 10*time.Second), Hints: hintBus,
		OnMerged: acts.RequestReleaseAfterHandMerge, Log: log.With("component", "mergequeue")}
	go mw.Run(ctx)
	// Each open change request, or the change requests of one run, has a preview
	// environment that follows its head, CI and ttl (M20.1, D219, D262).
	pe := &previewenv.Reconciler{Store: st, Source: prov, Files: prov, Drivers: acts.Drivers, Starter: previewEnvStarter{c: c}, Statuses: prov,
		Hints: hintBus, Domain: cfg.PreviewsDomain, Interval: max(cfg.PollInterval, 30*time.Second), Log: log.With("component", "previewenv")}
	go pe.Run(ctx)
	closer := &intake.Closer{Store: st, Trackers: trackers, Interval: max(cfg.PollInterval, 10*time.Second),
		Log: log.With("component", "closer")}
	go closer.Run(ctx)

	if cfg.IntakeLabel != "" {
		in := &intake.Intake{
			Store:    st,
			Trackers: trackers,
			Config:   prov,
			Label:    cfg.IntakeLabel,
			Interval: max(cfg.PollInterval, 10*time.Second),
			Hints:    hintBus,
			Log:      log.With("component", "intake"),
			ListProjects: func(ctx context.Context) ([]intake.Project, error) {
				active, err := st.ListPrimaryProjectRepos(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]intake.Project, 0, len(active))
				for _, a := range active {
					out = append(out, intake.Project{
						ID:         a.ProjectID,
						Repo:       a.FullName,
						BaseBranch: a.BaseBranch,
						Provider:   a.Provider,
					})
				}
				return out, nil
			},
		}
		go in.Run(ctx)
		log.Info("intake polling", "label", cfg.IntakeLabel, "interval", in.Interval)

		// A flag at full for its project's cleanup days gets the issue that
		// removes it, which intake syncs like any other (D154, D163).
		fc := &flagcleanup.Poller{Store: st, Trackers: trackers, Label: cfg.IntakeLabel, Interval: max(cfg.PollInterval, 5*time.Minute),
			Log: log.With("component", "flagcleanup"),
			ListProjects: func(ctx context.Context) ([]flagcleanup.Project, error) {
				active, err := st.ListPrimaryProjectRepos(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]flagcleanup.Project, 0, len(active))
				for _, a := range active {
					out = append(out, flagcleanup.Project{ID: a.ProjectID, Repo: a.FullName})
				}
				return out, nil
			}}
		go fc.Run(ctx)

	}
	sch := &scheduler.Scheduler{
		Store: st,
		Starter: temporalStarter{
			c:             c,
			files:         prov,
			models:        cfg.Models,
			egressAllowed: egressSigner != nil,
			drivers:       acts.Drivers,
			sizes:         st,
			podMax:        cfg.PodMax,
		},
		LookupProject: func(ctx context.Context, id uuid.UUID) (scheduler.Project, bool, error) {
			a, err := st.GetPrimaryRepoForProject(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				return scheduler.Project{}, false, nil
			}
			if err != nil {
				return scheduler.Project{}, false, err
			}
			repos, err := st.ListProjectRepos(ctx, id)
			if err != nil {
				return scheduler.Project{}, false, err
			}
			p := scheduler.Project{Repo: a.FullName, BaseBranch: a.BaseBranch}
			if len(repos) > 1 {
				for _, r := range repos {
					p.Repos = append(p.Repos, activities.RepoRef{FullName: r.FullName, BaseBranch: r.BaseBranch, Primary: r.Primary})
				}
			}
			return p, true, nil
		},
		Limit:    cfg.MaxConcurrentIssues,
		Interval: schedulerInterval,
		Log:      log.With("component", "scheduler"),
	}
	go sch.Run(ctx)
	log.Info("scheduler running", "maxConcurrentIssues", sch.Limit)
	return c, func() { w.Stop(); c.Close() }, nil
}

// releaseRepo gives the release drivers the provider of a repository's
// connection (D210); a provider that cannot say answers with its own kind.
type releaseRepo struct{ connectors.Provider }

func (p releaseRepo) RepoProviderKind(ctx context.Context, repo string) (domain.GitProviderKind, error) {
	if k, ok := p.Provider.(interface {
		RepoProviderKind(context.Context, string) (domain.GitProviderKind, error)
	}); ok {
		return k.RepoProviderKind(ctx, repo)
	}
	return p.ProviderKind(), nil
}
