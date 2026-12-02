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
	"github.com/misarescu/frankie/internal/secrets"
	"github.com/misarescu/frankie/internal/store"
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
}

// Server holds the API's dependencies.
type Server struct {
	Store *store.Store
	Hub   *Hub
	Log   *slog.Logger
	// Signaler delivers human gate decisions, steers and aborts to
	// workflows; nil when the control plane runs without Temporal.
	Signaler Signaler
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
	// Router resolves git connections and repositories (M11).
	Router *router.Router
	// IssueText overrides Router as where an edited spec is written and
	// commented (D153); tests set it.
	IssueText issueTextSource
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
	// Webhooks keeps connections' webhook secrets and registers their
	// repositories' webhooks (M12, D155); nil without a credentials key.
	Webhooks *webhookreg.Registrar
	// Rollouts starts a flag's rollout when a member resumes it (D161); nil
	// without Temporal.
	Rollouts activities.RolloutStarter
	// Planner starts an epic's planning (D178); nil without Temporal.
	Planner PlanStarter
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
	mux.HandleFunc("GET /api/auth/sso/{provider}/callback", s.ssoCallback)

	// Authenticated self-service account & token routes (viewer+).
	mux.HandleFunc("GET /api/auth/me", s.requireAuth(domain.RoleViewer, s.authMe))
	mux.HandleFunc("PATCH /api/auth/me", s.requireAuth(domain.RoleViewer, s.updateMe))
	mux.HandleFunc("POST /api/auth/password", s.requireAuth(domain.RoleViewer, s.changePassword))
	mux.HandleFunc("GET /api/auth/sso/{provider}/link", s.requireAuth(domain.RoleViewer, s.ssoLink))
	mux.HandleFunc("DELETE /api/auth/identities/{id}", s.requireAuth(domain.RoleViewer, s.unlinkIdentity))
	mux.HandleFunc("GET /api/tokens", s.requireAuth(domain.RoleViewer, s.listTokens))
	mux.HandleFunc("POST /api/tokens", s.requireAuth(domain.RoleViewer, s.createToken))
	mux.HandleFunc("DELETE /api/tokens/{id}", s.requireAuth(domain.RoleViewer, s.revokeToken))

	// Administrator user & invite management (admin only, D146).
	mux.HandleFunc("GET /api/users", s.requireAuth(domain.RoleAdmin, s.listUsers))
	mux.HandleFunc("POST /api/users", s.requireAuth(domain.RoleAdmin, s.createUser))
	mux.HandleFunc("PATCH /api/users/{id}", s.requireAuth(domain.RoleAdmin, s.updateUser))
	mux.HandleFunc("DELETE /api/users/{id}/sessions", s.requireAuth(domain.RoleAdmin, s.revokeUserSessions))
	mux.HandleFunc("GET /api/invites", s.requireAuth(domain.RoleAdmin, s.listInvites))
	mux.HandleFunc("POST /api/invites", s.requireAuth(domain.RoleAdmin, s.createInvite))
	mux.HandleFunc("DELETE /api/invites/{id}", s.requireAuth(domain.RoleAdmin, s.deleteInvite))

	// Model providers (D166): anyone signed in reads, an administrator writes
	// (D146); the API key is write-only.
	mux.HandleFunc("GET /api/providers", s.requireAuth(domain.RoleViewer, s.listProviders))
	mux.HandleFunc("POST /api/providers", s.requireAuth(domain.RoleAdmin, s.createProvider))
	mux.HandleFunc("PUT /api/providers/{id}", s.requireAuth(domain.RoleAdmin, s.updateProvider))
	mux.HandleFunc("DELETE /api/providers/{id}", s.requireAuth(domain.RoleAdmin, s.deleteProvider))
	mux.HandleFunc("POST /api/providers/discover", s.requireAuth(domain.RoleAdmin, s.discoverModels))
	mux.HandleFunc("POST /api/providers/lookup", s.requireAuth(domain.RoleAdmin, s.lookupModel))
	mux.HandleFunc("GET /api/models", s.requireAuth(domain.RoleViewer, s.listModels))

	// Administrator git connections & repositories (admin only, M11).
	mux.HandleFunc("GET /api/connections", s.requireAuth(domain.RoleAdmin, s.listConnections))
	mux.HandleFunc("POST /api/connections", s.requireAuth(domain.RoleAdmin, s.createConnection))
	mux.HandleFunc("GET /api/settings/changes", s.requireAuth(domain.RoleAdmin, s.listSettingsChanges))
	mux.HandleFunc("PATCH /api/connections/{id}", s.requireAuth(domain.RoleAdmin, s.updateConnection))
	mux.HandleFunc("DELETE /api/connections/{id}", s.requireAuth(domain.RoleAdmin, s.deleteConnection))
	mux.HandleFunc("POST /api/connections/{id}/test", s.requireAuth(domain.RoleAdmin, s.testConnection))
	mux.HandleFunc("GET /api/connections/{id}/repositories", s.requireAuth(domain.RoleAdmin, s.listConnectionRepositories))
	mux.HandleFunc("POST /api/connections/{id}/webhook-secret", s.requireAuth(domain.RoleAdmin, s.rotateWebhookSecret))
	mux.HandleFunc("POST /api/connections/{id}/webhooks/register", s.requireAuth(domain.RoleAdmin, s.registerWebhooks))
	mux.HandleFunc("GET /api/repositories", s.requireAuth(domain.RoleAdmin, s.listRepositories))
	mux.HandleFunc("POST /api/repositories", s.requireAuth(domain.RoleAdmin, s.createRepository))
	mux.HandleFunc("PATCH /api/repositories/{id}", s.requireAuth(domain.RoleAdmin, s.updateRepository))
	mux.HandleFunc("DELETE /api/repositories/{id}", s.requireAuth(domain.RoleAdmin, s.deleteRepository))
	mux.HandleFunc("PATCH /api/projects/{project}", s.requireAuth(domain.RoleAdmin, s.renameProject))
	mux.HandleFunc("DELETE /api/projects/{project}", s.requireAuth(domain.RoleAdmin, s.deleteProject))
	mux.HandleFunc("GET /api/projects/{project}/deletion", s.requireAuth(domain.RoleAdmin, s.projectDeletion))
	mux.HandleFunc("GET /api/projects/{project}/repositories", s.requireAuth(domain.RoleAdmin, s.listProjectRepositories))
	mux.HandleFunc("POST /api/projects/{project}/repositories", s.requireAuth(domain.RoleAdmin, s.linkProjectRepository))
	mux.HandleFunc("PUT /api/projects/{project}/repositories/order", s.requireAuth(domain.RoleAdmin, s.orderProjectRepositories))
	mux.HandleFunc("DELETE /api/projects/{project}/repositories/{id}", s.requireAuth(domain.RoleAdmin, s.unlinkProjectRepository))

	// Core reads (viewer+; selected preview-judge reads open only in PreviewMode, D146).
	mux.HandleFunc("GET /api/runs", s.requireAuth(domain.RoleViewer, s.listRuns))
	mux.HandleFunc("GET /api/runs/{id}", s.requireAuth(domain.RoleViewer, s.getRun))
	mux.HandleFunc("GET /api/runs/{id}/events", s.requireAuth(domain.RoleViewer, s.listEvents))
	mux.HandleFunc("GET /api/runs/{id}/stream", s.requireAuth(domain.RoleViewer, s.streamEvents))
	mux.HandleFunc("GET /api/approvals", s.requireAuth(domain.RoleViewer, s.listApprovals))
	mux.HandleFunc("GET /api/runs/{id}/steps", s.requireRead(true, s.listSteps))
	mux.HandleFunc("GET /api/runs/{id}/plan", s.requireAuth(domain.RoleViewer, s.listPlan))
	mux.HandleFunc("GET /api/questions", s.requireAuth(domain.RoleViewer, s.listQuestions))
	mux.HandleFunc("GET /api/projects", s.requireAuth(domain.RoleViewer, s.listProjects))
	mux.HandleFunc("GET /api/issues", s.requireRead(true, s.listIssues))
	mux.HandleFunc("GET /api/issues/{key}", s.requireRead(true, s.getIssue))
	mux.HandleFunc("GET /api/specs", s.requireAuth(domain.RoleViewer, s.listSpecs))
	mux.HandleFunc("GET /api/plans", s.requireAuth(domain.RoleViewer, s.listPlans))
	mux.HandleFunc("GET /api/projects/{project}/merge-queue", s.requireAuth(domain.RoleViewer, s.getMergeQueue))
	mux.HandleFunc("GET /api/projects/{project}/flags", s.requireAuth(domain.RoleViewer, s.listFlags))
	mux.HandleFunc("GET /api/projects/{project}/settings", s.requireAuth(domain.RoleViewer, s.getProjectSettings))
	mux.HandleFunc("GET /api/projects/{project}/workflows", s.requireAuth(domain.RoleViewer, s.getWorkflows))
	mux.HandleFunc("GET /api/releases", s.requireAuth(domain.RoleViewer, s.listReleases))
	mux.HandleFunc("GET /api/releases/{id}", s.requireAuth(domain.RoleViewer, s.getRelease))
	mux.HandleFunc("GET /api/version", s.requireRead(true, s.GetVersion))

	// Operational writes (member+, D146).
	mux.HandleFunc("GET /api/projects/{project}/members", s.requireProject(domain.RoleViewer, locateByPrefix, s.listProjectMembers))
	mux.HandleFunc("PUT /api/projects/{project}/members/{user_id}", s.guard(access{min: domain.RoleAdmin, project: locateByPrefix, deploymentAdmin: true}, s.putProjectMember))
	mux.HandleFunc("DELETE /api/projects/{project}/members/{user_id}", s.guard(access{min: domain.RoleAdmin, project: locateByPrefix, deploymentAdmin: true}, s.deleteProjectMember))
	mux.HandleFunc("POST /api/gates/{id}/decision", s.requireProject(domain.RoleMember, locateByStepRun, s.decideGate))
	mux.HandleFunc("POST /api/steps/{id}/steer", s.requireProject(domain.RoleMember, locateByStepRun, s.steerStep))
	mux.HandleFunc("POST /api/steps/{id}/abort", s.requireProject(domain.RoleMember, locateByStepRun, s.abortStep))
	mux.HandleFunc("PUT /api/projects/{project}/settings", s.requireProject(domain.RoleMember, locateByPrefix, s.putProjectSettings))
	mux.HandleFunc("POST /api/projects/{project}/workflows/validate", s.requireProject(domain.RoleMember, locateByPrefix, s.validateWorkflows))
	mux.HandleFunc("POST /api/projects/{project}/workflows/save", s.requireProject(domain.RoleMember, locateByPrefix, s.saveWorkflows))
	mux.HandleFunc("POST /api/projects/{project}/flags/{key}/rollout", s.requireProject(domain.RoleMember, locateByPrefix, s.resumeFlagRollout))
	mux.HandleFunc("POST /api/projects/{project}/issues", s.requireProject(domain.RoleMember, locateByPrefix, s.createIssue))
	mux.HandleFunc("POST /api/issues/start", s.requireProject(domain.RoleMember, locateByBodyKeys, s.startIssues))
	mux.HandleFunc("POST /api/issues/{key}/retry", s.requireProject(domain.RoleMember, locateByIssueKey, s.retryIssue))
	mux.HandleFunc("POST /api/issues/{key}/complete", s.requireProject(domain.RoleMember, locateByIssueKey, s.completeIssue))
	mux.HandleFunc("POST /api/issues/{key}/cancel", s.requireProject(domain.RoleMember, locateByIssueKey, s.cancelIssue))
	mux.HandleFunc("POST /api/issues/{key}/spec", s.requireProject(domain.RoleMember, locateByIssueKey, s.decideSpec))
	mux.HandleFunc("PUT /api/issues/{key}/spec", s.requireProject(domain.RoleMember, locateByIssueKey, s.editSpec))
	mux.HandleFunc("POST /api/issues/{key}/plan", s.requireProject(domain.RoleMember, locateByIssueKey, s.startPlan))
	mux.HandleFunc("POST /api/issues/{key}/split", s.requireProject(domain.RoleMember, locateByIssueKey, s.startSplit))
	mux.HandleFunc("PUT /api/issues/{key}/plan", s.requireProject(domain.RoleMember, locateByIssueKey, s.editPlan))
	mux.HandleFunc("POST /api/issues/{key}/plan/decision", s.requireProject(domain.RoleMember, locateByIssueKey, s.decidePlan))
	mux.HandleFunc("POST /api/projects/{project}/ideas", s.requireProject(domain.RoleMember, locateByPrefix, s.planIdea))
	mux.HandleFunc("POST /api/questions/{id}/answer", s.requireProject(domain.RoleMember, locateByQuestion, s.answerQuestion))
}
