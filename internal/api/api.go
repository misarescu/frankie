// Package api is the control plane's HTTP API for the web UI (web/) and the CLI,
// on the API port, which agent pods cannot reach. M1: runs, transcript replay and
// live transcript streaming (docs/spec/07-observability.md, FR-OB-1, FR-OB-2).
// M3: the approvals inbox and decisions on human gates (docs/spec/03, FR-WF-3).
// M4: a run's steps, and steering or aborting a running agent step (docs/spec/04).
// M5: projects, issues, scheduling and spec approval (D59, D62, D64).
// M7: releases (D130). M7.1: the build commit, for previews (D131).
// M12: the merge queue view (D156). M13: flags and project settings (D154, D159).
// M14: the workflow and role editor (D169).
// M10: users, sessions, SSO, roles and per-person API tokens; every API request
// is authenticated and writes record the signed-in person (D144-D147).
package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/misarescu/frankie/internal/auth"
	"github.com/misarescu/frankie/internal/configedit"
	"github.com/misarescu/frankie/internal/connectors/router"
	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/objectstore"
	"github.com/misarescu/frankie/internal/previewproxy"
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/sizing"
	"github.com/misarescu/frankie/internal/store"
	"github.com/misarescu/frankie/internal/tracker"
	"github.com/misarescu/frankie/internal/trackerconn"
	"github.com/misarescu/frankie/internal/webhookreg"
	"github.com/misarescu/frankie/internal/workflow"
	"github.com/misarescu/frankie/internal/workflow/activities"
)

// AuthConfig configures M10 authentication and session cookies (D144-D147).
type AuthConfig struct {
	// SessionTTL is how long a browser session lasts; default 7 days.
	SessionTTL time.Duration
	// PublicURL is the external origin (e.g. https://frankie.example.com) used
	// for SSO callback URLs, Origin checks and Secure cookies.
	PublicURL string
	// AllowedOrigins are additional trusted origins for cookie-authenticated writes.
	AllowedOrigins []string
	// SecureCookie overrides automatic Secure cookie detection when non-nil.
	SecureCookie *bool
	// StateSigner signs OAuth/OIDC state cookies (required when SSO is enabled).
	StateSigner *auth.StateSigner
	// SSO handles Google, GitLab and GitHub sign-in; nil disables SSO.
	SSO *auth.SSOService
	// LoginIPLimiter and LoginUserLimiter rate-limit password sign-in and invite
	// acceptance; defaults are initialized when nil.
	LoginIPLimiter   *auth.RateLimiter
	LoginUserLimiter *auth.RateLimiter
	// PreviewMode is enabled ONLY in values-preview.yaml (D146 (4)): it keeps
	// the preview judge's read endpoints open and accepts PreviewToken for the
	// preview setup Job. Never enabled in production.
	PreviewMode  bool
	PreviewToken string
	// PreviewUser, when set, is the seeded administrator every request without
	// a credential acts as, in a light Frankie preview (M20.1, D266): the
	// preview proxy in front already admitted the person, so there is no second
	// sign-in. Distinct from PreviewMode, which is the D131 judge's mode.
	PreviewUser *domain.User
}

// Server holds the API's dependencies.
type Server struct {
	Store *store.Store
	// Objects keeps Verify evidence (M20, D216); nil when no object store is
	// configured, and evidence is then not kept.
	Objects objectstore.Store
	Hub     *Hub
	Log     *slog.Logger
	// Signaler delivers human gate decisions, steers and aborts to
	// workflows; nil when the control plane runs without Temporal.
	Signaler Signaler
	// Canceler cancels the run of an issue a person stops (D226); nil
	// without Temporal.
	Canceler Canceler
	// Queries reads the merge queue workflows for the merge queue view
	// (D156); nil without Temporal, which reads the queue from Postgres.
	Queries workflow.QueueQuerier
	// Checks reads a commit's CI checks for a queued change request.
	Checks CommitStatuser
	// Auth configures sessions, SSO, roles and rate limits (M10, D144-D147).
	Auth AuthConfig
	// Version is the commit the control plane was built from, for GET
	// /api/version and GET /version (D131); empty when the build stamped none.
	Version string
	// MaxConcurrentIssues is the scheduler's limit, for the plans the start
	// endpoint returns (D62).
	MaxConcurrentIssues int
	// PodMax is the platform's cap on the pod sizes a project sets per role
	// (M21, D276); the zero Cap lets any.
	PodMax sizing.Cap
	// Router resolves git connections and repositories (M11).
	Router *router.Router
	// Trackers overrides the git host of each project's primary repository
	// as where its issues are read, written and commented (D153, D230); tests
	// set it.
	Trackers tracker.Resolver
	// IssueWriter overrides the writer over Router for POST
	// /api/projects/{project}/issues (D174); tests set it.
	IssueWriter issueWriter
	// PlanWriter overrides the writer over Router for an approved plan's issues
	// (D178); tests set it.
	PlanWriter planWriter
	// IntakeLabel is the label every issue Frankie writes carries, so the
	// intake sync takes it in (D174); empty writes none.
	IntakeLabel string
	// Secrets encrypts and decrypts git connection credentials at rest (M11).
	Secrets *secrets.Box
	// TrackerConns resolves tracker connections and runs their OAuth flow (M19,
	// D213, D232); nil without a credentials key.
	TrackerConns *trackerconn.Service
	// Webhooks keeps connections' webhook secrets and registers their
	// repositories' webhooks (M12, D155); nil without a credentials key.
	Webhooks *webhookreg.Registrar
	// TrackerWebhooks registers tracker connections' webhooks (M19, D238); nil
	// without a credentials key.
	TrackerWebhooks *webhookreg.TrackerRegistrar
	// Rollouts starts a flag's rollout when a member resumes it (D161); nil
	// without Temporal.
	Rollouts activities.RolloutStarter
	// Planner starts an epic's planning (D178); nil without Temporal.
	Planner PlanStarter
	// Reverter starts a person's revert of a merged issue (D228); nil
	// without Temporal.
	Reverter RevertStarter
	// Verifier creates a Verify run and starts its workflow (M20, D249); nil
	// without Temporal.
	Verifier activities.VerifyStarter
	// Providers registers saved model providers' models with the gateway
	// (D166); nil leaves a save unregistered, which it reports.
	Providers ProviderSync
	// Catalog lists the models a provider offers and prices them (D170); nil
	// refuses to discover models and to save a model that has no stored price.
	Catalog ModelCatalog
	// DefaultModel is the platform default model ref (agent.model). Its
	// provider cannot be deleted or lose it.
	DefaultModel string
	// Editor changes a project's workflows and roles (M14, D169); nil without
	// a git connection router.
	Editor *configedit.Editor
	// Previews is the preview proxy's gate, which also serves the handshake
	// and forward-auth routes (M20.1, D263); nil answers 404 on both.
	Previews *previewproxy.Gate
	// hashPasswordFn overrides auth.HashPassword in unit tests.
	hashPasswordFn func(string) (string, error)
}

func (s *Server) hashPassword(password string) (string, error) {
	if s.hashPasswordFn != nil {
		return s.hashPasswordFn(password)
	}
	return auth.HashPassword(password)
}

// Register adds the API routes to mux.
func (s *Server) Register(mux *http.ServeMux) {
	if s.Auth.SessionTTL <= 0 {
		s.Auth.SessionTTL = 7 * 24 * time.Hour
	}
	if s.Auth.LoginIPLimiter == nil {
		s.Auth.LoginIPLimiter = auth.NewRateLimiter(15, 5*time.Minute)
	}
	if s.Auth.LoginUserLimiter == nil {
		s.Auth.LoginUserLimiter = auth.NewRateLimiter(5, 5*time.Minute)
	}

	// Public sign-in surface (D145, D146).
	mux.HandleFunc("GET /api/auth/providers", s.authProviders)
	mux.HandleFunc("POST /api/auth/login", s.login)
	mux.HandleFunc("POST /api/auth/logout", s.logout)
	mux.HandleFunc("GET /api/auth/invites/{token}", s.getInvitePreview)
	mux.HandleFunc("POST /api/auth/invites/accept", s.acceptInvite)
	mux.HandleFunc("GET /api/auth/sso/{provider}/start", s.ssoStart)
	// Preview reach (M20.1, D263): both do their own sign-in checks, because the
	// caller of the second has no Frankie session.
	mux.HandleFunc("GET /api/previews/authorize", s.previewAuthorize)
	mux.HandleFunc("GET /api/previews/auth", s.previewForwardAuth)
	mux.HandleFunc("GET /api/auth/sso/{provider}/callback", s.ssoCallback)

	// Authenticated self-service account & token routes: any signed-in person.
	mux.HandleFunc("GET /api/auth/me", s.requireAuth(s.authMe))
	mux.HandleFunc("PATCH /api/auth/me", s.requireAuth(s.updateMe))
	mux.HandleFunc("POST /api/auth/password", s.requireAuth(s.changePassword))
	mux.HandleFunc("GET /api/auth/sso/{provider}/link", s.requireAuth(s.ssoLink))
	mux.HandleFunc("DELETE /api/auth/identities/{id}", s.requireAuth(s.unlinkIdentity))
	mux.HandleFunc("GET /api/tokens", s.requireAuth(s.listTokens))
	mux.HandleFunc("POST /api/tokens", s.requireAuth(s.createToken))
	mux.HandleFunc("DELETE /api/tokens/{id}", s.requireAuth(s.revokeToken))

	// Administrator user, invite & role management (deployment administrators
	// only, D146, D187, D188). The role catalogue is read by anyone signed in,
	// to name roles in forms.
	mux.HandleFunc("GET /api/users", s.requireAdmin(s.listUsers))
	mux.HandleFunc("POST /api/users", s.requireAdmin(s.createUser))
	mux.HandleFunc("PATCH /api/users/{id}", s.requireAdmin(s.updateUser))
	mux.HandleFunc("DELETE /api/users/{id}/sessions", s.requireAdmin(s.revokeUserSessions))
	mux.HandleFunc("GET /api/invites", s.requireAdmin(s.listInvites))
	mux.HandleFunc("POST /api/invites", s.requireAdmin(s.createInvite))
	mux.HandleFunc("DELETE /api/invites/{id}", s.requireAdmin(s.deleteInvite))
	mux.HandleFunc("GET /api/roles", s.requireAuth(s.listRoles))
	mux.HandleFunc("POST /api/roles", s.requireAdmin(s.createRole))
	mux.HandleFunc("PUT /api/roles/{name}", s.requireAdmin(s.updateRole))
	mux.HandleFunc("DELETE /api/roles/{name}", s.requireAdmin(s.deleteRole))

	// Model providers (D166): anyone signed in reads, an administrator writes
	// (D146); the API key is write-only.
	mux.HandleFunc("GET /api/providers", s.requireAuth(s.listProviders))
	mux.HandleFunc("POST /api/providers", s.requireAdmin(s.createProvider))
	mux.HandleFunc("PUT /api/providers/{id}", s.requireAdmin(s.updateProvider))
	mux.HandleFunc("DELETE /api/providers/{id}", s.requireAdmin(s.deleteProvider))
	mux.HandleFunc("POST /api/providers/discover", s.requireAdmin(s.discoverModels))
	mux.HandleFunc("POST /api/providers/lookup", s.requireAdmin(s.lookupModel))
	mux.HandleFunc("GET /api/models", s.requireAuth(s.listModels))

	// Driver credentials (D207): anyone signed in reads (the secret is
	// write-only), an administrator writes.
	mux.HandleFunc("GET /api/driver-credentials", s.requireAuth(s.listDriverCredentials))
	mux.HandleFunc("POST /api/driver-credentials", s.requireAdmin(s.createDriverCredential))
	mux.HandleFunc("PUT /api/driver-credentials/{id}", s.requireAdmin(s.updateDriverCredential))
	mux.HandleFunc("DELETE /api/driver-credentials/{id}", s.requireAdmin(s.deleteDriverCredential))

	// Administrator git connections & repositories (M11). Linking a repository
	// to a project exposes its code to the project's members, so it stays with
	// the administrator (D187).
	mux.HandleFunc("GET /api/connections", s.requireAdmin(s.listConnections))
	mux.HandleFunc("POST /api/connections", s.requireAdmin(s.createConnection))
	mux.HandleFunc("GET /api/settings/changes", s.requireAdmin(s.listSettingsChanges))
	mux.HandleFunc("PATCH /api/connections/{id}", s.requireAdmin(s.updateConnection))
	mux.HandleFunc("DELETE /api/connections/{id}", s.requireAdmin(s.deleteConnection))
	mux.HandleFunc("POST /api/connections/{id}/test", s.requireAdmin(s.testConnection))
	mux.HandleFunc("GET /api/connections/{id}/repositories", s.requireAdmin(s.listConnectionRepositories))
	mux.HandleFunc("POST /api/connections/{id}/webhook-secret", s.requireAdmin(s.rotateWebhookSecret))
	mux.HandleFunc("POST /api/connections/{id}/webhooks/register", s.requireAdmin(s.registerWebhooks))
	mux.HandleFunc("GET /api/repositories", s.requireAdmin(s.listRepositories))

	// Issue tracker connections, their OAuth apps and a project's tracker (M19,
	// D213, D232). A tracker's tokens reach every project that names it, so like
	// git connections it stays with the administrator (D187). The OAuth
	// callback is a signed-in route that answers with redirects.
	mux.HandleFunc("GET /api/trackers", s.requireAdmin(s.listTrackers))
	mux.HandleFunc("POST /api/trackers", s.requireAdmin(s.createTracker))
	mux.HandleFunc("PATCH /api/trackers/{id}", s.requireAdmin(s.updateTracker))
	mux.HandleFunc("DELETE /api/trackers/{id}", s.requireAdmin(s.deleteTracker))
	mux.HandleFunc("POST /api/trackers/{id}/test", s.requireAdmin(s.testTracker))
	mux.HandleFunc("POST /api/trackers/{id}/webhooks/register", s.requireAdmin(s.registerTrackerWebhooks))
	mux.HandleFunc("PUT /api/trackers/{id}/webhook-secret", s.requireAdmin(s.setTrackerWebhookSecret))
	mux.HandleFunc("GET /api/trackers/{id}/scopes", s.requireAdmin(s.listTrackerScopes))
	mux.HandleFunc("GET /api/trackers/{id}/oauth/start", s.requireAdmin(s.startTrackerOAuth))
	mux.HandleFunc("GET /api/trackers/oauth/callback", s.trackerOAuthCallback)
	mux.HandleFunc("GET /api/tracker-oauth-apps", s.requireAdmin(s.listTrackerOAuthApps))
	mux.HandleFunc("GET /api/tracker-oauth-apps/{kind}", s.requireAdmin(s.getTrackerOAuthApp))
	mux.HandleFunc("PUT /api/tracker-oauth-apps/{kind}", s.requireAdmin(s.putTrackerOAuthApp))
	mux.HandleFunc("DELETE /api/tracker-oauth-apps/{kind}", s.requireAdmin(s.deleteTrackerOAuthApp))
	mux.HandleFunc("GET /api/projects/{project}/tracker", s.requireProject(domain.PermViewProject, locateByPrefix, s.getProjectTracker))
	mux.HandleFunc("PUT /api/projects/{project}/tracker", s.requireAdmin(s.putProjectTracker))
	mux.HandleFunc("POST /api/repositories", s.requireAdmin(s.createRepository))
	mux.HandleFunc("PATCH /api/repositories/{id}", s.requireAdmin(s.updateRepository))
	mux.HandleFunc("DELETE /api/repositories/{id}", s.requireAdmin(s.deleteRepository))
	mux.HandleFunc("PATCH /api/projects/{project}", s.requireAdmin(s.renameProject))
	mux.HandleFunc("DELETE /api/projects/{project}", s.requireAdmin(s.deleteProject))
	mux.HandleFunc("GET /api/projects/{project}/deletion", s.requireAdmin(s.projectDeletion))
	mux.HandleFunc("GET /api/projects/{project}/repositories", s.requireProject(domain.PermViewProject, locateByPrefix, s.listProjectRepositories))
	mux.HandleFunc("POST /api/projects/{project}/repositories", s.requireAdmin(s.linkProjectRepository))
	mux.HandleFunc("PUT /api/projects/{project}/repositories/order", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.orderProjectRepositories))
	mux.HandleFunc("DELETE /api/projects/{project}/repositories/{id}", s.requireAdmin(s.unlinkProjectRepository))

	// Reads: a project's data needs project.view there; the lists that span
	// projects hold the caller's projects only (D187). Selected preview-judge
	// reads open only in PreviewMode (D146).
	mux.HandleFunc("GET /api/metrics/steps", s.requireProject(domain.PermViewProject, locateByProjectQuery, s.getStepMetrics))
	mux.HandleFunc("GET /api/runs", s.requireAuth(s.listRuns))
	mux.HandleFunc("GET /api/runs/{id}", s.requireProject(domain.PermViewProject, locateByRun, s.getRun))
	mux.HandleFunc("GET /api/runs/{id}/events", s.requireProject(domain.PermViewProject, locateByRun, s.listEvents))
	mux.HandleFunc("GET /api/runs/{id}/stream", s.requireProject(domain.PermViewProject, locateByRun, s.streamEvents))
	mux.HandleFunc("GET /api/approvals", s.requireAuth(s.listApprovals))
	mux.HandleFunc("GET /api/runs/{id}/steps", s.requireRead(true, locateByRun, s.listSteps))
	mux.HandleFunc("GET /api/runs/{id}/plan", s.requireProject(domain.PermViewProject, locateByRun, s.listPlan))
	mux.HandleFunc("GET /api/questions", s.requireAuth(s.listQuestions))
	mux.HandleFunc("GET /api/projects", s.requireAuth(s.listProjects))
	mux.HandleFunc("GET /api/issues", s.requireRead(true, locateByProjectQuery, s.listIssues))
	mux.HandleFunc("GET /api/issues/{key}", s.requireRead(true, locateByIssueKey, s.getIssue))
	mux.HandleFunc("GET /api/specs", s.requireAuth(s.listSpecs))
	mux.HandleFunc("GET /api/plans", s.requireAuth(s.listPlans))
	mux.HandleFunc("GET /api/triage", s.requireAuth(s.listTriage))
	mux.HandleFunc("GET /api/projects/{project}/merge-queue", s.requireProject(domain.PermViewProject, locateByPrefix, s.getMergeQueue))
	mux.HandleFunc("GET /api/projects/{project}/previews", s.requireProject(domain.PermViewProject, locateByPrefix, s.listPreviews))
	mux.HandleFunc("POST /api/projects/{project}/previews/{key}/extend", s.requireProject(domain.PermRunIssues, locateByPrefix, s.extendPreview))
	mux.HandleFunc("POST /api/projects/{project}/previews/{key}/remove", s.requireProject(domain.PermRunIssues, locateByPrefix, s.removePreview))
	mux.HandleFunc("GET /api/projects/{project}/flags", s.requireProject(domain.PermViewProject, locateByPrefix, s.listFlags))
	mux.HandleFunc("GET /api/projects/{project}/settings", s.requireProject(domain.PermViewProject, locateByPrefix, s.getProjectSettings))
	mux.HandleFunc("GET /api/projects/{project}/workflows", s.requireProject(domain.PermViewProject, locateByPrefix, s.getWorkflows))
	mux.HandleFunc("GET /api/releases", s.requireProject(domain.PermViewProject, locateByProjectQuery, s.listReleases))
	mux.HandleFunc("GET /api/releases/{id}", s.requireProject(domain.PermViewProject, locateByRelease, s.getRelease))
	mux.HandleFunc("GET /api/version", s.requireRead(true, nil, s.GetVersion))

	// Writes: each takes the permission of what it changes in the project it
	// acts on (D187, D188).
	mux.HandleFunc("GET /api/projects/{project}/members", s.requireProject(domain.PermViewProject, locateByPrefix, s.listProjectMembers))
	mux.HandleFunc("PUT /api/projects/{project}/members/{user_id}", s.requireProject(domain.PermManageMembers, locateByPrefix, s.putProjectMember))
	mux.HandleFunc("DELETE /api/projects/{project}/members/{user_id}", s.requireProject(domain.PermManageMembers, locateByPrefix, s.deleteProjectMember))
	mux.HandleFunc("POST /api/gates/{id}/decision", s.requireProject(domain.PermDecideChanges, locateGate, s.decideGate))
	mux.HandleFunc("POST /api/steps/{id}/steer", s.requireProject(domain.PermInteractAgents, locateByStepRun, s.steerStep))
	mux.HandleFunc("POST /api/steps/{id}/abort", s.requireProject(domain.PermInteractAgents, locateByStepRun, s.abortStep))
	mux.HandleFunc("PUT /api/projects/{project}/settings", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.putProjectSettings))
	mux.HandleFunc("GET /api/projects/{project}/sizes", s.requireProject(domain.PermViewProject, locateByPrefix, s.getRoleSizes))
	mux.HandleFunc("PUT /api/projects/{project}/sizes/{role}", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.putRoleSize))
	mux.HandleFunc("DELETE /api/projects/{project}/sizes/{role}", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.deleteRoleSize))
	mux.HandleFunc("POST /api/projects/{project}/workflows/validate", s.requireProject(domain.PermEditWorkflows, locateByPrefix, s.validateWorkflows))
	mux.HandleFunc("POST /api/projects/{project}/workflows/save", s.requireProject(domain.PermEditWorkflows, locateByPrefix, s.saveWorkflows))
	mux.HandleFunc("POST /api/projects/{project}/flags/{key}/rollout", s.requireProject(domain.PermDecideReleases, locateByPrefix, s.resumeFlagRollout))
	mux.HandleFunc("POST /api/projects/{project}/verify/runs", s.requireProject(domain.PermRunVerify, locateByPrefix, s.startVerifyRun))
	mux.HandleFunc("POST /api/projects/{project}/verify/map", s.requireProject(domain.PermRunVerify, locateByPrefix, s.startVerifyMap))
	mux.HandleFunc("GET /api/verify/evidence/{id}", s.requireRead(false, locateVerifyEvidence, s.getVerifyEvidence))
	mux.HandleFunc("GET /api/projects/{project}/verify", s.requireProject(domain.PermViewProject, locateByPrefix, s.getVerify))
	mux.HandleFunc("GET /api/projects/{project}/verify/runs", s.requireProject(domain.PermViewProject, locateByPrefix, s.listVerifyRuns))
	mux.HandleFunc("GET /api/verify-runs/{id}", s.requireProject(domain.PermViewProject, locateByVerifyRun, s.getVerifyRun))
	mux.HandleFunc("GET /api/projects/{project}/verify/credentials", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.listVerifyCredentials))
	mux.HandleFunc("POST /api/projects/{project}/verify/credentials", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.createVerifyCredential))
	mux.HandleFunc("PUT /api/projects/{project}/verify/credentials/{id}", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.updateVerifyCredential))
	mux.HandleFunc("DELETE /api/projects/{project}/verify/credentials/{id}", s.requireProject(domain.PermProjectSettings, locateByPrefix, s.deleteVerifyCredential))
	mux.HandleFunc("POST /api/projects/{project}/issues", s.requireProject(domain.PermWriteIssues, locateByPrefix, s.createIssue))
	mux.HandleFunc("POST /api/issues/start", s.requireProject(domain.PermRunIssues, locateByBodyKeys, s.startIssues))
	mux.HandleFunc("POST /api/issues/stop", s.requireProject(domain.PermRunIssues, locateByBodyKeys, s.stopIssues))
	mux.HandleFunc("POST /api/issues/ready", s.requireProject(domain.PermEditSpecs, locateByBodyKeys, s.markReady))
	mux.HandleFunc("POST /api/issues/archive", s.requireProject(domain.PermRunIssues, locateByBodyKeys, s.archiveDrafts))
	mux.HandleFunc("POST /api/issues/merge-duplicates", s.requireProject(domain.PermRunIssues, locateByBodyKeys, s.mergeDuplicates))
	mux.HandleFunc("POST /api/issues/{key}/retry", s.requireProject(domain.PermRunIssues, locateByIssueKey, s.retryIssue))
	mux.HandleFunc("POST /api/issues/{key}/complete", s.requireProject(domain.PermRunIssues, locateByIssueKey, s.completeIssue))
	mux.HandleFunc("POST /api/issues/{key}/cancel", s.requireProject(domain.PermRunIssues, locateByIssueKey, s.cancelIssue))
	mux.HandleFunc("POST /api/issues/{key}/spec", s.requireProject(domain.PermEditSpecs, locateByIssueKey, s.decideSpec))
	mux.HandleFunc("POST /api/issues/{key}/triage", s.requireProject(domain.PermWriteIssues, locateByIssueKey, s.decideTriage))
	mux.HandleFunc("PUT /api/issues/{key}/spec", s.requireProject(domain.PermEditSpecs, locateByIssueKey, s.editSpec))
	mux.HandleFunc("POST /api/issues/{key}/revert", s.requireProject(domain.PermDecideChanges, locateByIssueKey, s.revertIssue))
	mux.HandleFunc("POST /api/issues/{key}/plan", s.requireProject(domain.PermWriteIssues, locateByIssueKey, s.startPlan))
	mux.HandleFunc("POST /api/issues/{key}/split", s.requireProject(domain.PermWriteIssues, locateByIssueKey, s.startSplit))
	mux.HandleFunc("PUT /api/issues/{key}/plan", s.requireProject(domain.PermWriteIssues, locateByIssueKey, s.editPlan))
	mux.HandleFunc("POST /api/issues/{key}/plan/decision", s.requireProject(domain.PermWriteIssues, locateByIssueKey, s.decidePlan))
	mux.HandleFunc("POST /api/projects/{project}/ideas", s.requireProject(domain.PermWriteIssues, locateByPrefix, s.planIdea))
	mux.HandleFunc("POST /api/questions/{id}/answer", s.requireProject(domain.PermInteractAgents, locateByQuestion, s.answerQuestion))
}
