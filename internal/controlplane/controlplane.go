// Package controlplane wires the control plane's components into one process
// (docs/spec/01-architecture.md): the store, the git proxy for agent pods, and
// the API. Temporal workers, connectors and the scheduler join as M1 proceeds.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/client-go/kubernetes"

	"github.com/misarescu/frankie/internal/api"
	"github.com/misarescu/frankie/internal/buildinfo"
	"github.com/misarescu/frankie/internal/configedit"
	"github.com/misarescu/frankie/internal/connectors"
	"github.com/misarescu/frankie/internal/connectors/github"
	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/drivers"
	"github.com/misarescu/frankie/internal/gateway"
	"github.com/misarescu/frankie/internal/gitproxy"
	"github.com/misarescu/frankie/internal/hints"
	"github.com/misarescu/frankie/internal/issuewrite"
	"github.com/misarescu/frankie/internal/modelcatalog"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/previewproxy"
	"github.com/misarescu/frankie/internal/providers"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/trackerconn"
	"github.com/misarescu/frankie/internal/verifymap"
	"github.com/misarescu/frankie/internal/verifyschedule"
	"github.com/misarescu/frankie/internal/webhookreg"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// webhookReconcileInterval is how often the control plane makes sure each
// connection has a webhook secret and its repositories their webhooks (D155).
const webhookReconcileInterval = time.Hour

// Config is the control plane's configuration. Secrets come from the
// environment; the rest from a JSON file rendered by the chart (LoadConfigFile).
type Config struct {
	DatabaseURL string
	// PodMax caps the agent pod sizes a project sets per role (M21, D276).
	PodMax sizing.Cap
	// GitProxyKey signs git proxy tokens (D21); at least 32 bytes.
	GitProxyKey []byte
	// CredentialsKey encrypts git connection credentials at rest in Postgres
	// (M11); at least 32 bytes when set.
	CredentialsKey []byte
	// EgressKey signs egress tokens (D80), which the egress proxy verifies
	// with the same key; at least 32 bytes when EgressProjectAllow is set.
	EgressKey []byte
	// EgressProjectAllow lets projects add hosts to the egress list in their
	// `.factory/config.yaml` (egressProxy.projectAllow, D80).
	EgressProjectAllow bool
	// APIToken is the static bearer token accepted ONLY when Auth.PreviewMode
	// is true (M7.1 preview judge, D146). Ignored in production.
	APIToken string
	// Auth configures M10 sign-in, sessions, allowlist and SSO (D144-D147).
	Auth AuthConfig
	// Repos holds legacy Helm-configured repositories seeded once into Postgres
	// on upgrade (M11).
	Repos []RepoConfig
	// GitHubToken authenticates legacy Helm-seeded GitHub repositories (D26, M11).
	GitHubToken string
	// WebhooksPublicURL is where the webhook receiver is reached from the
	// internet (webhooks.publicURL). When set, the control plane keeps each
	// connection's secret and registers its repositories' webhooks (D155).
	WebhooksPublicURL string
	// PreviewsDomain is the suffix of preview hosts (previews.domain, M20.1,
	// D263): a preview is at https://<key>.<domain>. Empty turns the preview
	// proxy off. It needs Auth.PublicURL and the credentials key.
	PreviewsDomain string
	// PreviewsListen is where the preview proxy listens when main opens its
	// listener (previews.listen); DefaultPreviewsListen when empty.
	PreviewsListen string
	// PreviewsUpstreams are the host patterns a preview's upstream must match
	// (previews.upstreams); empty allows none.
	PreviewsUpstreams []string
	// ObjectStore is where Verify evidence is kept (M20, D216): kind s3 or fs,
	// or none, which runs without evidence.
	ObjectStore objectstore.Config
	// SeedDir holds SQL files applied once, in name order, after the
	// migrations, the bootstrap and the repositories: the seed data of a light
	// Frankie preview (M20.1, D266). Empty means no seed.
	SeedDir string
	// DBWait bounds how long startup waits for Postgres (and Temporal); default 2 minutes.
	DBWait time.Duration

	// Workflows run only when TemporalAddress is set.
	TemporalAddress   string
	TemporalNamespace string
	GatewayAdminURL   string
	GatewayMasterKey  string
	Agent             activities.AgentConfig
	// Models are the platform's default model ref and where the provider
	// profiles come from; runs are checked against them when they start.
	Models Models
	// ProviderSeeds are the Helm values' providers, imported once (D166).
	ProviderSeeds []providers.Seed
	// ProviderSyncInterval is how often the models registered at the gateway
	// are made equal to the providers again; default 5 minutes.
	ProviderSyncInterval time.Duration
	Gate                 activities.GateConfig
	Services             activities.ServicesConfig
	Toolchain            ToolchainConfig
	Kube                 kubernetes.Interface // where agent pods are launched
	IntakeLabel          string
	PollInterval         time.Duration
	// MaxConcurrentIssues is how many issues may hold a run at once (D62); at least 1.
	MaxConcurrentIssues int
}

// Listeners are where the control plane serves.
type Listeners struct {
	API      net.Listener // health, readiness, API and UI
	GitProxy net.Listener // reachable from agent pods (NetworkPolicy)
	// Previews serves the preview hosts (M20.1, D263); nil when
	// Config.PreviewsDomain is empty.
	Previews net.Listener
}

// Run connects to Postgres, applies migrations and serves until ctx ends.
func Run(ctx context.Context, cfg Config, lis Listeners, log *slog.Logger) error {
	signer, err := gitproxy.NewSigner(cfg.GitProxyKey)
	if err != nil {
		return err
	}
	var credBox *secrets.Box
	if len(cfg.CredentialsKey) > 0 {
		if credBox, err = secrets.NewBox(cfg.CredentialsKey); err != nil {
			return fmt.Errorf("controlplane: credentials key: %w", err)
		}
	}
	if err := validateAuthConfig(cfg); err != nil {
		return err
	}
	if err := validatePreviews(cfg); err != nil {
		return err
	}
	if (cfg.PreviewsDomain != "") != (lis.Previews != nil) {
		return errors.New("controlplane: the previews listener and previews.domain go together")
	}
	authCfg, err := buildAuthConfig(cfg)
	if err != nil {
		return err
	}
	if cfg.Auth.Allowlist.DefaultRole != "" {
		log.Warn("auth.allowlist.defaultRole is ignored: a person the allowlist provisions belongs to no project until an administrator adds them (D187)",
			"defaultRole", cfg.Auth.Allowlist.DefaultRole)
	}

	var fallbackGH connectors.Provider
	var staticResolver gitproxy.Resolver
	if cfg.GitHubToken != "" {
		fallbackGH = github.NewClient(cfg.GitHubToken, "")
	}
	if len(cfg.Repos) > 0 && credBox == nil {
		var authorize func(*http.Request)
		if cfg.GitHubToken != "" {
			authorize = github.TokenAuthorizer(cfg.GitHubToken)
		}
		upstreams := map[string]string{}
		for _, r := range cfg.Repos {
			upstreams[r.Name] = r.Upstream
		}
		if staticResolver, err = gitproxy.StaticResolver(upstreams, authorize); err != nil {
			return err
		}
	}
	if len(cfg.Repos) > 0 && credBox != nil {
		if _, err := buildHelmRepoSeeds(cfg.Repos); err != nil {
			return err
		}
	}

	objects, err := objectstore.New(cfg.ObjectStore)
	if err != nil {
		return err
	}
	logObjectStore(log, cfg.ObjectStore)

	st, err := openStore(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := store.Migrate(ctx, st.Pool()); err != nil {
		return err
	}
	if err := runBootstrapAdmin(ctx, st, cfg.Auth.BootstrapAdmin, log); err != nil {
		return err
	}
	if err := seedRepos(ctx, st, credBox, cfg, log); err != nil {
		return err
	}
	if cfg.SeedDir != "" {
		if applied, err := st.ApplySeedOnce(ctx, cfg.SeedDir); err != nil {
			return fmt.Errorf("controlplane: seed %s: %w", cfg.SeedDir, err)
		} else if applied {
			log.Info("applied the seed", "dir", cfg.SeedDir)
		}
	}
	if cfg.Auth.PreviewUser {
		if authCfg.PreviewUser, err = ensurePreviewUser(ctx, st); err != nil {
			return err
		}
	}
	provSvc, catalog, err := startProviders(ctx, st, credBox, &cfg, log)
	if err != nil {
		return err
	}
	go pruneSessionsLoop(ctx, st, log)

	connRouter := router.New(st, credBox, fallbackGH)
	var resolver gitproxy.Resolver = connRouter
	if staticResolver != nil {
		resolver = gitproxy.ResolverFunc(func(ctx context.Context, repo string) (gitproxy.Upstream, error) {
			if up, err := connRouter.Upstream(ctx, repo); err == nil {
				return up, nil
			}
			return staticResolver.Upstream(ctx, repo)
		})
	}

	log.Info("database ready", "seedRepos", len(cfg.Repos))
	// The webhook receiver (D152, D155) announces hints on Postgres; the bus
	// wakes the loops that poll. Without a receiver nothing is announced and
	// the polls run on their intervals.
	hintBus := hints.NewBus()
	go hintBus.Listen(ctx, func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, cfg.DatabaseURL) },
		log.With("component", "hints"))
	var registrar *webhookreg.Registrar
	if credBox != nil {
		registrar = &webhookreg.Registrar{Store: st, Providers: connRouter, Secrets: credBox, PublicURL: cfg.WebhooksPublicURL,
			Log: log.With("component", "webhooks")}
		if cfg.WebhooksPublicURL != "" {
			go registrar.Run(ctx, webhookReconcileInterval)
			log.Info("webhook registration", "publicURL", cfg.WebhooksPublicURL, "interval", webhookReconcileInterval)
		}
	}
	// Tracker connections (M19): without the credentials key there are none.
	var trackerConns *trackerconn.Service
	var trackerHooks *webhookreg.TrackerRegistrar
	if credBox != nil {
		trackerConns = &trackerconn.Service{Store: st, Box: credBox, Connectors: trackerConnectors()}
		// Tracker webhooks (D238): register with webhooks.publicURL set, on
		// start, hourly, and refresh the ones about to expire.
		trackerHooks = &webhookreg.TrackerRegistrar{Store: st, Conns: trackerConns, Secrets: credBox, PublicURL: cfg.WebhooksPublicURL,
			Log: log.With("component", "tracker-webhooks")}
		if cfg.WebhooksPublicURL != "" {
			go trackerHooks.Run(ctx, webhookReconcileInterval)
		}
	}
	// Each project's issues come through its tracker (D213 (1), D230): the
	// tracker connection and scope it names, else the git host of its primary
	// repository. Intake, write-back, the writers and the API share it.
	trackers := newTrackerResolver(st, connRouter, trackerConns)
	var signaler api.Signaler // stays nil without Temporal: decisions are refused
	var canceler api.Canceler // nil without Temporal: an issue cannot be stopped
	var queries workflow.QueueQuerier
	var rollouts activities.RolloutStarter // nil without Temporal: a rollout cannot be resumed
	var planner api.PlanStarter            // nil without Temporal: an epic cannot be planned
	var reverter api.RevertStarter         // nil without Temporal: a merged issue cannot be reverted
	var verifier activities.VerifyStarter  // nil without Temporal: a Verify run cannot be started
	if cfg.TemporalAddress != "" {
		var creds drivers.Credentials // nil without the credentials key (D207)
		if credBox != nil {
			creds = driverCredentials{store: st, box: credBox}
		}
		c, stop, err := startWorkflows(ctx, cfg, st, signer, connRouter, hintBus, creds, trackers, objects, credBox, log)
		if err != nil {
			return err
		}
		defer stop()
		signaler, canceler, queries, rollouts = c, c, c, flagRolloutStarter{c: c}
		planner = planStarter{c: c, files: connRouter, egressAllowed: cfg.EgressProjectAllow, sizes: st, podMax: cfg.PodMax}
		reverter = revertStarter{c: c}
		verifier = &VerifyStarter{Store: st, Files: connRouter, Client: c}
		// Targets with a cron schedule start their runs (D250).
		vs := &verifyschedule.Poller{Store: st, Files: connRouter, Starter: verifier, Log: log.With("component", "verify-schedule"),
			Maintainer: &verifymap.Maintainer{Files: connRouter, Service: &verifymap.Service{Issues: st, Writer: &issuewrite.Writer{Trackers: trackers, Store: st, Label: cfg.IntakeLabel}, PublicURL: cfg.Auth.PublicURL}},
			ListProjects: func(ctx context.Context) ([]verifyschedule.Project, error) {
				active, err := st.ListPrimaryProjectRepos(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]verifyschedule.Project, 0, len(active))
				for _, a := range active {
					out = append(out, verifyschedule.Project{ID: a.ProjectID, Repo: a.FullName, BaseBranch: a.BaseBranch})
				}
				return out, nil
			}}
		go vs.Run(ctx)
	}

	hub := api.NewHub(cfg.DatabaseURL, log.With("component", "events"))
	go hub.Run(ctx)
	mux := http.NewServeMux()
	apiSrv := &api.Server{
		Store: st, Objects: objects, Hub: hub, Log: log, Signaler: signaler, Canceler: canceler, Auth: authCfg,
		Version: buildinfo.Commit(), MaxConcurrentIssues: cfg.MaxConcurrentIssues, PodMax: cfg.PodMax,
		Router: connRouter, Trackers: trackers, IntakeLabel: cfg.IntakeLabel, Secrets: credBox, TrackerConns: trackerConns, Webhooks: registrar, TrackerWebhooks: trackerHooks, Queries: queries, Checks: connRouter, Rollouts: rollouts, Planner: planner, Reverter: reverter, Verifier: verifier,
		Providers: provSvc, Catalog: catalog, DefaultModel: cfg.Models.Default,
		// The workflow and role editor (D169) reads and writes through the
		// project's connection, and checks models against the providers in
		// Postgres as it validates, so one added in the UI validates at once.
		Editor: &configedit.Editor{Repo: connRouter, Issues: st, Models: editorModels(cfg.Models),
			Trackers: trackers, Writer: &issuewrite.Writer{Trackers: trackers, Store: st, Label: cfg.IntakeLabel}},
	}
	var previewGate *previewproxy.Gate
	if cfg.PreviewsDomain != "" {
		if previewGate, err = newPreviewGate(cfg, st); err != nil {
			return err
		}
		apiSrv.Previews = previewGate
	}
	apiSrv.Register(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := st.Pool().Ping(r.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /version", apiSrv.GetVersion)

	servers := []*http.Server{
		{Handler: api.NoFraming(mux), ReadHeaderTimeout: 10 * time.Second},
		{Handler: gitproxy.New(signer, resolver, log.With("component", "gitproxy")), ReadHeaderTimeout: 10 * time.Second},
	}
	listeners := []net.Listener{lis.API, lis.GitProxy}
	if previewGate != nil {
		servers = append(servers, newPreviewProxy(previewGate, cfg.PreviewsUpstreams, log))
		listeners = append(listeners, lis.Previews)
		log.Info("previews", "domain", cfg.PreviewsDomain, "listen", lis.Previews.Addr().String(), "upstreams", cfg.PreviewsUpstreams)
		if len(cfg.PreviewsUpstreams) == 0 {
			log.Warn("previews.upstreams is empty: the preview proxy reaches no preview until the administrator lists the hosts it may connect to")
		}
	}
	errs := make(chan error, len(servers))
	for i, srv := range servers {
		go func() {
			if err := srv.Serve(listeners[i]); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	log.Info("serving", "api", lis.API.Addr().String(), "gitproxy", lis.GitProxy.Addr().String())

	select {
	case <-ctx.Done():
	case err := <-errs:
		return fmt.Errorf("controlplane: serve: %w", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(shutdownCtx)
	}
	return nil
}

// logObjectStore says where evidence goes, or that it goes nowhere.
func logObjectStore(log *slog.Logger, c objectstore.Config) {
	switch c.Kind {
	case objectstore.KindS3:
		log.Info("object store", "kind", c.Kind, "endpoint", c.Endpoint, "region", c.Region, "bucket", c.Bucket, "pathStyle", c.PathStyle)
	case objectstore.KindFS:
		log.Info("object store", "kind", c.Kind, "dir", c.Dir)
	default:
		log.Info("object store", "kind", objectstore.KindNone, "note", "Verify evidence is not kept")
	}
}

// editorModels is what the workflow and role editor checks models against:
// the providers read from Postgres at each validation, as a run's start reads
// them (D166), and the platform default. Without a source it reports none, and
// the editor then leaves the model checks out with a warning.
func editorModels(m Models) func(context.Context) (configedit.Models, error) {
	return func(ctx context.Context) (configedit.Models, error) {
		out := configedit.Models{Default: m.Default}
		if m.Providers == nil {
			return out, nil
		}
		ps, err := m.Providers.Providers(ctx)
		if err != nil {
			return configedit.Models{}, fmt.Errorf("read model providers: %w", err)
		}
		out.Providers = ps
		return out, nil
	}
}

// startProviders seeds the model providers from the Helm values once, starts
// keeping the gateway's models equal to the providers (D166), and makes the
// service where runs read the providers they may use. A control plane without
// a gateway address or a credentials key serves the table but registers
// nothing.
func startProviders(ctx context.Context, st *store.Store, credBox *secrets.Box, cfg *Config, log *slog.Logger) (*providers.Service, *modelcatalog.Catalog, error) {
	svc := &providers.Service{Store: st, Box: credBox, Log: log.With("component", "providers")}
	var costMap modelcatalog.CostMapFunc
	if cfg.GatewayAdminURL != "" && cfg.GatewayMasterKey != "" {
		gw, err := gateway.New(cfg.GatewayAdminURL, cfg.GatewayMasterKey)
		if err != nil {
			return nil, nil, err
		}
		svc.Gateway = gw
		costMap = gw.CostMap
	}
	// Prices come from the gateway's cost map and OpenRouter's public list, and
	// a person types none (D170); the daily refresh keeps them current.
	catalog := modelcatalog.New(&http.Client{Timeout: 30 * time.Second}, costMap)
	svc.Prices = catalog
	if err := svc.SeedOnce(ctx, cfg.ProviderSeeds); err != nil {
		return nil, nil, err
	}
	interval := cfg.ProviderSyncInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	go svc.Run(ctx, interval)
	go svc.RunPriceRefresh(ctx, providers.DefaultPriceRefresh)
	cfg.Models.Providers = svc
	return svc, catalog, nil
}

// seedRepos migrates legacy Helm-configured GitHub repositories into Postgres
// once (M11). When no credentials key is configured (legacy unit tests), it
// falls back to ensureProjects.
func seedRepos(ctx context.Context, st *store.Store, credBox *secrets.Box, cfg Config, log *slog.Logger) error {
	if len(cfg.Repos) == 0 {
		return nil
	}
	if credBox == nil {
		_, err := ensureProjects(ctx, st, cfg.Repos)
		return err
	}
	enc, err := credBox.Encrypt([]byte(cfg.GitHubToken))
	if err != nil {
		return fmt.Errorf("controlplane: encrypt seed github token: %w", err)
	}
	hint := secrets.Hint(string(domain.AuthTypeToken), cfg.GitHubToken, nil, nil)
	seeds, err := buildHelmRepoSeeds(cfg.Repos)
	if err != nil {
		return err
	}
	seeded, err := st.SeedHelmReposOnce(ctx, store.NewGitConnection{
		Name:                "GitHub (migrated from Helm)",
		Provider:            domain.GitProviderGitHub,
		AuthType:            domain.AuthTypeToken,
		BaseURL:             domain.GitProviderGitHub.DefaultBaseURL(),
		EncryptedCredential: enc,
		CredentialHint:      hint,
		CreatedBy:           "system:helm-seed",
	}, seeds)
	if err != nil {
		return fmt.Errorf("controlplane: seed helm repositories: %w", err)
	}
	if seeded {
		log.Info("seeded repositories from Helm into Postgres", "count", len(seeds))
	}
	return nil
}

func buildHelmRepoSeeds(repos []RepoConfig) ([]store.HelmRepoSeed, error) {
	seeds := make([]store.HelmRepoSeed, 0, len(repos))
	for _, r := range repos {
		cloneURL, err := domain.NormalizeConnectionURL(r.Upstream)
		if err != nil {
			return nil, fmt.Errorf("controlplane: repo %q: invalid upstream: %w", r.Name, err)
		}
		seeds = append(seeds, store.HelmRepoSeed{
			FullName:   r.Name,
			KeyPrefix:  r.KeyPrefix,
			BaseBranch: r.BaseBranch,
			CloneURL:   cloneURL,
		})
	}
	return seeds, nil
}

// openStore retries until Postgres accepts connections: in a cluster the
// control plane may start before the database is ready.
func openStore(ctx context.Context, cfg Config, log *slog.Logger) (*store.Store, error) {
	wait := cfg.DBWait
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for {
		st, err := store.Open(ctx, cfg.DatabaseURL)
		if err == nil {
			return st, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("controlplane: database not reachable after %s: %w", wait, err)
		}
		log.Info("waiting for database", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
