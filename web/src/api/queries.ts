// Server state (D141): one queryOptions factory per resource of the control
// plane API, under the query keys every page shares, so a page, the sidebar
// and the palette reading one resource make one request and see one answer.

import { keepPreviousData, queryOptions } from "@tanstack/react-query";
import type { Approval } from "@/approvals";
import { apiFetch, notifyUnauthorized, type APIToken, type AuthProviders, type Invite, type InvitePreview, type Me, type User } from "@/auth";
import type { GitConnection, RemoteRepository, Repository, SettingsChange } from "@/connections";
import type { DriverCredential } from "@/driver-credentials";
import type { ProjectTracker, TrackerConnection, TrackerOAuthApp, TrackerScope } from "@/trackers";
import type { ModelProvider } from "@/providers";
import type { RunEvent, RunSummary } from "@/events";
import type { Flags, ProjectSettings } from "@/flags";
import type { Previews } from "@/previews";
import type { ProjectMembers } from "@/members";
import type { RolesCatalogue } from "@/roles";
import { detailWithTotal, summaryWithTotal, type IssueDetail, type IssueSummary, type Project } from "@/issues";
import type { PlanInbox } from "@/plan";
import type { TriageInbox } from "@/triage";
import { getProjectDeletion } from "@/projects-admin";
import type { Question } from "@/questions";
import type { MergeQueue } from "@/mergequeue";
import { isLive, type ReleaseDetail, type ReleaseSummary } from "@/releases";
import { isActiveRun } from "@/runs";
import type { Spec } from "@/specs";
import { isActiveVerify, type VerifyOverview, type VerifyRun, type VerifyRunDetail } from "@/verify";
import type { RoleSizes } from "@/sizes";
import type { VerifyCredential } from "@/verify-credentials";
import type { PlanStep, Step } from "@/steps";
import { repoQuery, validateChange, type ChangeFile, type ModelCatalog, type WorkflowsView } from "@/workflows";

export const keys = {
  me: ["auth", "me"] as const,
  providers: ["auth", "providers"] as const,
  invitePreview: (token: string) => ["auth", "invite", token] as const,
  tokens: ["tokens"] as const,
  users: ["users"] as const,
  invites: ["invites"] as const,
  roles: ["roles"] as const,
  connections: ["connections"] as const,
  modelProviders: ["model-providers"] as const,
  driverCredentials: ["driver-credentials"] as const,
  trackers: ["trackers"] as const,
  trackerOAuthApps: ["trackers", "oauth-apps"] as const,
  trackerScopes: (id: string) => ["trackers", id, "scopes"] as const,
  projectTracker: (project: string) => ["project-tracker", project] as const,
  settingsChanges: ["connections", "changes"] as const,
  connectionRepos: (id: string) => ["connections", id, "repositories"] as const,
  repositories: ["repositories"] as const,
  projects: ["projects"] as const,
  projectDeletion: (project: string) => ["project-deletion", project] as const,
  issues: (project: string) => ["issues", project] as const,
  issue: (key: string) => ["issue", key] as const,
  runs: ["runs"] as const,
  run: (id: string) => ["run", id, "summary"] as const,
  runSteps: (id: string) => ["run", id, "steps"] as const,
  runPlan: (id: string) => ["run", id, "plan"] as const,
  runEvents: (id: string) => ["run", id, "events"] as const,
  approvals: ["approvals"] as const,
  questions: ["questions"] as const,
  specs: ["specs"] as const,
  plans: ["plans"] as const,
  triage: ["triage"] as const,
  mergeQueue: (project: string) => ["merge-queue", project] as const,
  previews: (project: string) => ["previews", project] as const,
  flags: (project: string) => ["flags", project] as const,
  projectSettings: (project: string) => ["project-settings", project] as const,
  roleSizes: (project: string) => ["role-sizes", project] as const,
  projectMembers: (project: string) => ["project-members", project] as const,
  workflows: (project: string, repo?: string) => (repo ? (["workflows", project, repo] as const) : (["workflows", project] as const)),
  workflowCheck: (project: string, base: string, files: ChangeFile[], repo?: string) => (repo ? (["workflows", project, "check", base, files, repo] as const) : (["workflows", project, "check", base, files] as const)),
  models: ["models"] as const,
  verify: (project: string) => ["verify", project] as const,
  verifyRuns: (project: string, target?: string) => ["verify", project, "runs", target ?? ""] as const,
  verifyRun: (id: string) => ["verify-run", id] as const,
  verifyCredentials: (project: string) => ["verify-credentials", project] as const,
  releases: (project: string) => ["releases", project] as const,
  release: (id: string) => ["release", id] as const,
};

// ApiError is a read the API refused, with what it said.
export class ApiError extends Error {
  constructor(readonly status: number, message: string) {
    super(message);
  }
}

// getJSON reads one API resource. A failed request says why in words a
// person can act on: the control plane down (the web server answers 502), the
// web server gone, or what the API answered.
export async function getJSON<T>(url: string, fetchFn: typeof fetch = fetch, opts: { notify401?: boolean } = {}): Promise<T> {
  let r: Response;
  try {
    r = await fetchFn(url, { credentials: "same-origin" });
  } catch {
    throw new ApiError(0, "the web server did not answer; check your connection");
  }
  if (r.status === 502) throw new ApiError(502, "the control plane is not reachable");
  if (r.status === 401 && opts.notify401 !== false) notifyUnauthorized();
  if (!r.ok) throw new ApiError(r.status, (await r.text()).trim() || `status ${r.status}`);
  return r.json() as Promise<T>;
}

const enc = encodeURIComponent;

// meQuery resolves the signed-in user or null when unauthenticated (401).
export const meQuery = () => queryOptions({
  queryKey: keys.me,
  queryFn: async (): Promise<Me | null> => {
    let r: Response;
    try {
      r = await fetch("/api/auth/me", { credentials: "same-origin" });
    } catch {
      throw new ApiError(0, "the web server did not answer; check your connection");
    }
    if (r.status === 401) return null;
    if (r.status === 502) throw new ApiError(502, "the control plane is not reachable");
    if (!r.ok) throw new ApiError(r.status, (await r.text()).trim() || `status ${r.status}`);
    const body = await r.json() as { user: User; admin?: boolean; projects?: Me["projects"] };
    return { ...body.user, admin: body.admin ?? body.user.admin ?? false, projects: body.projects ?? {} };
  },
  staleTime: 60_000,
});

export const providersQuery = () => queryOptions({
  queryKey: keys.providers,
  queryFn: () => getJSON<AuthProviders>("/api/auth/providers", fetch, { notify401: false }),
  staleTime: 5 * 60_000,
});

export const invitePreviewQuery = (token: string) => queryOptions({
  queryKey: keys.invitePreview(token),
  queryFn: () => getJSON<InvitePreview>(`/api/auth/invites/${enc(token)}`, fetch, { notify401: false }),
  retry: false,
});

export const tokensQuery = () => queryOptions({
  queryKey: keys.tokens,
  queryFn: () => getJSON<APIToken[]>("/api/tokens"),
});

export const usersQuery = () => queryOptions({
  queryKey: keys.users,
  queryFn: () => getJSON<User[]>("/api/users"),
});

// The permission catalogue and the roles built from it (D188); any signed-in
// person reads it, an administrator edits it.
export const rolesQuery = () => queryOptions({
  queryKey: keys.roles,
  queryFn: () => getJSON<RolesCatalogue>("/api/roles"),
});

export const invitesQuery = () => queryOptions({
  queryKey: keys.invites,
  queryFn: () => getJSON<Invite[]>("/api/invites"),
});

export const connectionsQuery = () => queryOptions({
  queryKey: keys.connections,
  queryFn: () => getJSON<GitConnection[]>("/api/connections"),
});

export const connectionRemoteReposQuery = (id: string) => queryOptions({
  queryKey: keys.connectionRepos(id),
  queryFn: () => getJSON<RemoteRepository[]>(`/api/connections/${enc(id)}/repositories`),
  retry: false,
});

export const modelProvidersQuery = () => queryOptions({
  queryKey: keys.modelProviders,
  queryFn: () => getJSON<ModelProvider[]>("/api/providers"),
});

export const driverCredentialsQuery = () => queryOptions({
  queryKey: keys.driverCredentials,
  queryFn: () => getJSON<DriverCredential[]>("/api/driver-credentials"),
});

export const trackersQuery = () => queryOptions({
  queryKey: keys.trackers,
  queryFn: () => getJSON<TrackerConnection[]>("/api/trackers"),
});

export const trackerOAuthAppsQuery = () => queryOptions({
  queryKey: keys.trackerOAuthApps,
  queryFn: () => getJSON<TrackerOAuthApp[]>("/api/tracker-oauth-apps"),
});

// The scopes a connection can read come from the tracker itself: no retry on a
// refusal, which says the connection needs authorizing.
export const trackerScopesQuery = (id: string) => queryOptions({
  queryKey: keys.trackerScopes(id),
  queryFn: () => getJSON<TrackerScope[]>(`/api/trackers/${enc(id)}/scopes`),
  retry: false,
  staleTime: 60_000,
});

export const projectTrackerQuery = (project: string) => queryOptions({
  queryKey: keys.projectTracker(project),
  queryFn: () => getJSON<ProjectTracker>(`/api/projects/${enc(project)}/tracker`),
});

export const settingsChangesQuery = () => queryOptions({
  queryKey: keys.settingsChanges,
  queryFn: () => getJSON<SettingsChange[]>("/api/settings/changes"),
});

export const repositoriesQuery = () => queryOptions({
  queryKey: keys.repositories,
  queryFn: () => getJSON<Repository[]>("/api/repositories"),
});

export const projectsQuery = () => queryOptions({
  queryKey: keys.projects,
  queryFn: () => getJSON<Project[]>("/api/projects"),
  staleTime: 5 * 60_000,
});

// What deleting a project would do and what stops it (D183); never cached, so
// the dialog shows the work in progress as it is when it opens.
export const projectDeletionQuery = (project: string) => queryOptions({
  queryKey: keys.projectDeletion(project),
  queryFn: () => getProjectDeletion(apiFetch, project),
  staleTime: 0,
  gcTime: 0,
});

export const issuesQuery = (project: string) => queryOptions({
  queryKey: keys.issues(project),
  queryFn: () => getJSON<IssueSummary[]>(`/api/issues?project=${enc(project)}`).then((l) => l.map(summaryWithTotal)),
  refetchInterval: 10_000,
});

export const issueQuery = (key: string) => queryOptions({
  queryKey: keys.issue(key),
  queryFn: () => getJSON<IssueDetail>(`/api/issues/${enc(key)}`).then(detailWithTotal),
  refetchInterval: (q) => ((q.state.data?.live_runs.length ?? 0) > 0 ? 3_000 : 5_000),
});

export const runsQuery = () => queryOptions({
  queryKey: keys.runs,
  queryFn: () => getJSON<RunSummary[]>("/api/runs"),
  refetchInterval: 5_000,
});

// runQuery is one run as the run list has it (D143), also one older than the
// newest the list returns. It polls while the run goes, like its steps.
export const runQuery = (id: string) => queryOptions({
  queryKey: keys.run(id),
  queryFn: () => getJSON<RunSummary>(`/api/runs/${enc(id)}`),
  refetchInterval: (q) => (q.state.data && isActiveRun(q.state.data.Status) ? 3_000 : false),
});

// runStepsQuery polls a run's steps while it goes (live), and stops once it
// ended; the stream's state changes refresh it in between.
export const runStepsQuery = (id: string, live: boolean) => queryOptions({
  queryKey: keys.runSteps(id),
  queryFn: () => getJSON<Step[]>(`/api/runs/${enc(id)}/steps`),
  refetchInterval: live ? 3_000 : false,
});

// A run's plan is its snapshotted workflow (invariant 4): it never changes.
export const runPlanQuery = (id: string) => queryOptions({
  queryKey: keys.runPlan(id),
  queryFn: () => getJSON<PlanStep[]>(`/api/runs/${enc(id)}/plan`),
  staleTime: Infinity,
});

// RunEvents is what the stream has delivered of a run's transcript (stream.ts):
// its events in seq order, how it ended once it did, and whether the
// connection dropped and the browser is reconnecting.
export type RunEvents = { events: RunEvent[]; end: string | null; reconnecting: boolean };
export const noEvents: RunEvents = { events: [], end: null, reconnecting: false };

export const approvalsQuery = () => queryOptions({
  queryKey: keys.approvals,
  queryFn: () => getJSON<Approval[]>("/api/approvals"),
  refetchInterval: 5_000,
});

export const questionsQuery = () => queryOptions({
  queryKey: keys.questions,
  queryFn: () => getJSON<Question[]>("/api/questions"),
  refetchInterval: 5_000,
});

export const specsQuery = () => queryOptions({
  queryKey: keys.specs,
  queryFn: () => getJSON<Spec[]>("/api/specs"),
  refetchInterval: 5_000,
});

// The planner's breakdowns waiting for a person or being written (D178).
export const plansQuery = () => queryOptions({
  queryKey: keys.plans,
  queryFn: () => getJSON<PlanInbox[]>("/api/plans"),
  refetchInterval: 5_000,
});

// The workflows triage picked that wait for a person to confirm (D270).
export const triageQuery = () => queryOptions({
  queryKey: keys.triage,
  queryFn: () => getJSON<TriageInbox[]>("/api/triage"),
  refetchInterval: 5_000,
});

// The merge queue of a project, by its key prefix (D156); a queue moves
// within seconds, so it refetches every 5.
export const mergeQueueQuery = (project: string) => queryOptions({
  queryKey: keys.mergeQueue(project),
  queryFn: () => getJSON<MergeQueue>(`/api/projects/${enc(project)}/merge-queue`),
  refetchInterval: 5_000,
});

// A project's preview environments, by its key prefix (M20.1, D264); the
// reconciler deploys and removes them, so it refetches every 10 seconds.
export const previewsQuery = (project: string) => queryOptions({
  queryKey: keys.previews(project),
  queryFn: () => getJSON<Previews>(`/api/projects/${enc(project)}/previews`),
  refetchInterval: 10_000,
});

// A project's feature flags, by its key prefix (D159); a rollout moves through
// gates, so it refetches every 10 seconds.
export const flagsQuery = (project: string) => queryOptions({
  queryKey: keys.flags(project),
  queryFn: () => getJSON<Flags>(`/api/projects/${enc(project)}/flags`),
  refetchInterval: 10_000,
});

// A project's Verify page (M20, D252): its targets with their latest runs, the
// feature map and the runs. It follows a run that goes, and otherwise looks
// again from time to time: a schedule or a release starts runs on its own.
const verifyRefetch = (running: boolean) => (running ? 3_000 : 15_000);

export const verifyQuery = (project: string) => queryOptions({
  queryKey: keys.verify(project),
  queryFn: () => getJSON<VerifyOverview>(`/api/projects/${enc(project)}/verify`),
  refetchInterval: (q) => verifyRefetch(!!q.state.data?.targets.some((t) => t.latest && isActiveVerify(t.latest.status))),
});

export const verifyRunsQuery = (project: string, target?: string) => queryOptions({
  queryKey: keys.verifyRuns(project, target),
  queryFn: () => getJSON<VerifyRun[]>(`/api/projects/${enc(project)}/verify/runs?limit=50${target ? `&target=${enc(target)}` : ""}`),
  refetchInterval: (q) => verifyRefetch(!!q.state.data?.some((r) => isActiveVerify(r.status))),
});

export const verifyRunQuery = (id: string) => queryOptions({
  queryKey: keys.verifyRun(id),
  queryFn: () => getJSON<VerifyRunDetail>(`/api/verify-runs/${enc(id)}`),
  refetchInterval: (q) => (q.state.data && !isActiveVerify(q.state.data.status) ? false : 3_000),
});

// The Verify credentials of a project's targets, by the project's settings.
export const verifyCredentialsQuery = (project: string) => queryOptions({
  queryKey: keys.verifyCredentials(project),
  queryFn: () => getJSON<VerifyCredential[]>(`/api/projects/${enc(project)}/verify/credentials`),
});

// What a member changes about a project in the UI (D154).
export const projectSettingsQuery = (project: string) => queryOptions({
  queryKey: keys.projectSettings(project),
  queryFn: () => getJSON<ProjectSettings>(`/api/projects/${enc(project)}/settings`),
});

// The pod sizes a project sets per role, with what recent runs suggest and the
// platform's cap (M21, D276).
export const roleSizesQuery = (project: string) => queryOptions({
  queryKey: keys.roleSizes(project),
  queryFn: () => getJSON<RoleSizes>(`/api/projects/${enc(project)}/sizes`),
});

// The members of a project with their role there, and for a person who may
// manage them, everyone who could be added (D187).
export const projectMembersQuery = (project: string) => queryOptions({
  queryKey: keys.projectMembers(project),
  queryFn: () => getJSON<ProjectMembers>(`/api/projects/${enc(project)}/members`),
});

// What runs resolve for a project's workflows and roles at its base branch
// head (M14, D169). It changes only when someone merges, so it does not poll.
export const workflowsQuery = (project: string, repo?: string) => queryOptions({
  queryKey: keys.workflows(project, repo),
  queryFn: () => getJSON<WorkflowsView>(`/api/projects/${enc(project)}/workflows${repoQuery(repo)}`),
});

// workflowCheckQuery validates a proposed change against the base commit the
// editor read; the page asks again, a moment after each edit, with the files
// then, and keeps the last answer on screen meanwhile.
export const workflowCheckQuery = (project: string, base: string, files: ChangeFile[], repo?: string) => queryOptions({
  queryKey: keys.workflowCheck(project, base, files, repo),
  queryFn: () => validateChange(apiFetch, project, files, base, repo),
  enabled: files.length > 0,
  retry: false,
  staleTime: 60_000,
  placeholderData: keepPreviousData,
});

// The models the platform serves, with the API of each, and its default model
// (GET /api/models, D166): what a harness's model picker lists. A provider
// saved on the providers page refreshes it.
export const modelsQuery = () => queryOptions({
  queryKey: keys.models,
  queryFn: () => getJSON<ModelCatalog>("/api/models"),
  staleTime: 60_000,
});

export const releasesQuery = (project: string) => queryOptions({
  queryKey: keys.releases(project),
  queryFn: () => getJSON<ReleaseSummary[]>(`/api/releases?project=${enc(project)}`),
  refetchInterval: 10_000,
});

export const releaseQuery = (id: string) => queryOptions({
  queryKey: keys.release(id),
  queryFn: () => getJSON<ReleaseDetail>(`/api/releases/${enc(id)}`),
  refetchInterval: (q) => (q.state.data && isLive(q.state.data.status) ? 3_000 : 15_000),
});
