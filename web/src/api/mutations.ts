// Writes (D141, D146): one hook per write the UI makes, each sending the
// browser session cookie (apiFetch) and invalidating what it changes. The
// control plane records the authenticated user's identity from the session.

import { useMutation, useQueryClient, type QueryClient, type QueryKey } from "@tanstack/react-query";
import { decide, type Decision } from "@/approvals";
import { apiFetch, meFrom, type APIToken, type Invite, type Me, type User } from "@/auth";
import type { ConnectionAuthType, ConnectionTestResult, GitConnection, GitProviderKind, Repository, WebhookResponse } from "@/connections";
import { putProjectSettings, resumeFlagRollout } from "@/flags";
import { putProjectMember } from "@/members";
import { createRole, deleteRole, saveRole, type roleBody } from "@/roles";
import { deleteProject, renameProject } from "@/projects-admin";
import { linkRepository, orderRepositories, unlinkRepository } from "@/project-repos";
import { createIssue, type NewIssue } from "@/issue-write";
import { decidePlan, editPlan, planIdea, startPlan, startSplit, type PlanDecision, type PlanEdge, type PlanItem } from "@/plan";
import { archiveDrafts, markReady, mergeDuplicates } from "@/backlog";
import { cancelIssue, completeIssue, retryIssue, startIssues, stopIssues } from "@/issues";
import type { DriverCredential, DriverCredentialRequest } from "@/driver-credentials";
import type { ProjectTracker, TrackerConnection, TrackerKind, TrackerOAuthApp, TrackerRequest, TrackerTestResult, TrackerWebhookResult } from "@/trackers";
import type { DiscoverRequest, DiscoverResponse, LookupResponse, ProviderDelete, ProviderKind, ProviderRequest, ProviderWrite } from "@/providers";
import { answer } from "@/questions";
import { startVerifyMap, startVerifyRun } from "@/verify";
import type { RoleSize, RoleSizes } from "@/sizes";
import type { VerifyCredential, VerifyCredentialRequest } from "@/verify-credentials";
import { decideSpec, type SpecDecision } from "@/specs";
import { decideTriage } from "@/triage";
import { editSpec } from "@/spec-edit";
import { abort, steer } from "@/steps";
import { saveChange, type ChangeFile } from "@/workflows";
import { extendPreview, removePreview } from "@/previews";
import { revertIssue } from "@/mergequeue";
import { keys } from "./queries";

export type Write = "create-issue" | "start" | "retry" | "complete" | "cancel" | "decide-gate" | "answer" | "decide-spec" | "decide-triage" | "edit-spec" | "steer" | "abort" | "project-settings" | "resume-flag" | "save-workflows" | "project-member" | "role" | "project-repositories" | "project-admin" | "start-plan" | "start-split" | "edit-plan" | "decide-plan" | "plan-idea" | "stop" | "backlog" | "revert" | "preview";

// staleAfter lists what each write changes, as query key prefixes.
export function staleAfter(w: Write, key?: string): QueryKey[] {
  const issue: QueryKey[] = key ? [keys.issue(key)] : [["issue"]];
  switch (w) {
    case "create-issue":
    case "start":
    case "retry":
    case "complete":
    case "cancel":
    case "stop":
    case "backlog":
      return [["issues"], ["issue"], keys.runs, keys.specs];
    case "start-plan":
    case "start-split":
    case "plan-idea":
      return [["issues"], ["issue"], keys.runs, keys.plans];
    case "edit-plan":
      return [keys.plans, ...issue];
    case "revert":
      return [["merge-queue"], ["issue"], ["issues"], keys.runs];
    case "decide-plan":
      return [keys.plans, ["issue"], ["issues"], keys.runs];
    case "decide-gate":
      return [keys.approvals, ["issue"], ["issues"], keys.runs, ["run"], ["release"], ["releases"]];
    case "decide-triage":
      return [keys.triage, ...issue, ["issues"], keys.runs];
    case "answer":
      return [keys.questions, ["issue"], ["run"]];
    case "edit-spec":
    case "decide-spec":
      return [keys.specs, ...issue, ["issues"]];
    case "steer":
    case "abort":
      return [["run"], ["issue"], keys.runs];
    case "project-settings":
      return [["project-settings"], ["flags"]];
    case "project-repositories":
      return [keys.projects, keys.repositories, keys.connections, ["project-settings"]];
    case "project-admin":
      // A deleted project takes its issues, runs and releases with it; a rename shows in every picker.
      return [keys.projects, keys.repositories, keys.connections, ["project-settings"], ["issues"], ["issue"], keys.runs, ["releases"], ["flags"], keys.approvals];
    case "resume-flag":
      return [["flags"], keys.approvals, keys.runs];
    case "preview":
      return [["previews"], ["issue"]];
    case "save-workflows":
      return [["workflows"], ["issues"], keys.runs];
    case "project-member":
      return [["project-members"], ["project-settings"], keys.me, keys.roles];
    case "role":
      // A role's permissions apply at once, to what each person may do and see.
      return [keys.roles, keys.me, keys.users, keys.invites, ["project-members"]];
  }
}

// The workflow records a decision or an answer right after the signal the
// API answered 202 for, so the inbox refreshes once more a moment later.
const SETTLE_MS = 1500;

function refresh(qc: QueryClient, stale: QueryKey[], again = false) {
  const run = () => { for (const k of stale) void qc.invalidateQueries({ queryKey: k }); };
  run();
  if (again) setTimeout(run, SETTLE_MS);
}

async function jsonRequest<T>(fetchFn: typeof apiFetch, url: string, method: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(body);
  }
  const r = await fetchFn(url, init);
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  if (r.status === 204) return undefined as T;
  return r.json() as Promise<T>;
}

// ---- Auth & self-service account ----

export function useLogin() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { username: string; password: string }) => {
      const r = await fetch("/api/auth/login", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(v),
      });
      if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
      return (await r.json()) as { user: User };
    },
    onSuccess: ({ user }) => {
      // Signed in: the person's projects come from /api/auth/me.
      qc.setQueryData<Me | null>(keys.me, meFrom(user));
      void qc.invalidateQueries({ queryKey: keys.me });
    },
  });
}

export function useLogout() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const r = await fetch("/api/auth/logout", { method: "POST", credentials: "same-origin" });
      if (!r.ok && r.status !== 204) throw new Error((await r.text()).trim() || `status ${r.status}`);
    },
    onSuccess: () => {
      qc.clear();
      qc.setQueryData(keys.me, null);
    },
  });
}

export function useAcceptInvite() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { token: string; username: string; display_name: string; email: string; password: string }) => {
      const r = await fetch("/api/auth/invites/accept", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(v),
      });
      if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
      return (await r.json()) as { user: User };
    },
    onSuccess: ({ user }) => {
      qc.setQueryData<Me | null>(keys.me, meFrom(user));
      void qc.invalidateQueries({ queryKey: keys.me });
    },
  });
}

export function useUpdateProfile() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { display_name: string; email: string }) =>
      jsonRequest<{ user: User }>(apiFetch, "/api/auth/me", "PATCH", v),
    onSuccess: ({ user }) => {
      qc.setQueryData<Me | null>(keys.me, (known) => meFrom(user, known));
    },
  });
}

export function useChangePassword() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { current_password: string; new_password: string }) =>
      jsonRequest<void>(apiFetch, "/api/auth/password", "POST", v),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.me }),
  });
}

export function useUnlinkIdentity() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<void>(apiFetch, `/api/auth/identities/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.me }),
  });
}

export function useCreateToken() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { name: string; expires_in_days?: number }) =>
      jsonRequest<{ token: APIToken; secret: string }>(apiFetch, "/api/tokens", "POST", v),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.tokens }),
  });
}

export function useRevokeToken() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<void>(apiFetch, `/api/tokens/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.tokens }),
  });
}

// ---- Admin users & invites ----

export function useCreateUser() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { username: string; display_name: string; email: string; admin: boolean; projects: ProjectRoleRow[]; password: string }) =>
      jsonRequest<User>(apiFetch, "/api/users", "POST", v),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.users }),
  });
}

export function useUpdateUser() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { id: string; admin?: boolean; disabled?: boolean }) =>
      jsonRequest<User>(apiFetch, `/api/users/${encodeURIComponent(v.id)}`, "PATCH", {
        ...(v.admin !== undefined ? { admin: v.admin } : {}),
        ...(v.disabled !== undefined ? { disabled: v.disabled } : {}),
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.users });
      void qc.invalidateQueries({ queryKey: keys.me });
    },
  });
}

export function useRevokeUserSessions() {
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<void>(apiFetch, `/api/users/${encodeURIComponent(id)}/sessions`, "DELETE"),
  });
}

export function useCreateInvite() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { email?: string; admin: boolean; projects: ProjectRoleRow[]; expires_in_hours?: number }) =>
      jsonRequest<{ invite: Invite; token: string; path: string }>(apiFetch, "/api/invites", "POST", v),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.invites }),
  });
}

export function useDeleteInvite() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<void>(apiFetch, `/api/invites/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.invites }),
  });
}

// A project (by key prefix) and the role a person holds there.
export type ProjectRoleRow = { project: string; role: string };

// useSaveRole, useCreateRole and useDeleteRole edit the roles administrators
// define (D188); a change applies to everyone who holds the role at once.
export function useCreateRole() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: ReturnType<typeof roleBody>) => createRole(apiFetch, body),
    onSuccess: () => refresh(qc, staleAfter("role")),
  });
}

export function useSaveRole() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { name: string; body: ReturnType<typeof roleBody> }) => saveRole(apiFetch, v.name, v.body),
    onSuccess: () => refresh(qc, staleAfter("role")),
  });
}

export function useDeleteRole() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => deleteRole(apiFetch, name),
    onSuccess: () => refresh(qc, staleAfter("role")),
  });
}

// ---- Operational writes (by permission) ----

export function useStartIssues() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (issueKeys: string[]) => startIssues(apiFetch, issueKeys),
    onSuccess: () => refresh(qc, staleAfter("start")),
  });
}

// useStopIssues stops running issues (D226): their runs are canceled, and
// the run ends a moment after the reply, so the board refreshes again.
export function useStopIssues() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (issueKeys: string[]) => stopIssues(apiFetch, issueKeys),
    onSuccess: () => refresh(qc, staleAfter("stop"), true),
  });
}

// useBacklogAction runs one of the backlog's bulk actions on drafts (D227).
export function useBacklogAction() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { action: "ready" | "merge" | "archive"; keys: string[] }) =>
      (v.action === "ready" ? markReady : v.action === "merge" ? mergeDuplicates : archiveDrafts)(apiFetch, v.keys),
    onSuccess: () => refresh(qc, staleAfter("backlog")),
  });
}

// useCreateIssue writes an issue to the project's git host and keeps it as a
// draft (D174); prefix is the project's key prefix.
export function useCreateIssue(prefix: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (issue: NewIssue) => createIssue(apiFetch, prefix, issue),
    onSuccess: () => refresh(qc, staleAfter("create-issue")),
  });
}

// useStartPlan asks the planner to break an epic down (D178); its proposal
// then waits in the approvals inbox. The run starts a moment after the reply.
export function useStartPlan() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (key: string) => startPlan(apiFetch, key),
    onSuccess: () => refresh(qc, staleAfter("start-plan"), true),
  });
}

// useStartSplit asks the planner to split a story into one sub-issue per
// repository (D198); the split then waits in the approvals inbox.
export function useStartSplit() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (key: string) => startSplit(apiFetch, key),
    onSuccess: () => refresh(qc, staleAfter("start-split"), true),
  });
}

// usePlanIdea writes a rough idea as an epic to the git host and plans it (D178).
export function usePlanIdea(prefix: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (idea: string) => planIdea(apiFetch, prefix, idea),
    onSuccess: () => refresh(qc, staleAfter("plan-idea"), true),
  });
}

// useEditPlan saves a person's changes to a proposal before they decide on it.
export function useEditPlan() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { key: string; items: PlanItem[]; edges?: PlanEdge[] }) => editPlan(apiFetch, v.key, v.items, v.edges),
    onSuccess: (_, v) => refresh(qc, staleAfter("edit-plan", v.key)),
  });
}

// useDecidePlan approves a plan, which writes its issues, or sends it back.
export function useDecidePlan() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { key: string; decision: PlanDecision; feedback: string }) => decidePlan(apiFetch, v.key, v.decision, v.feedback),
    onSuccess: (_, v) => refresh(qc, staleAfter("decide-plan", v.key), v.decision === "reject"),
  });
}

export function useRetryIssue() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (key: string) => retryIssue(apiFetch, key),
    onSuccess: () => refresh(qc, staleAfter("retry")),
  });
}

export function useCompleteIssue() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (key: string) => completeIssue(apiFetch, key),
    onSuccess: () => refresh(qc, staleAfter("complete")),
  });
}

export function useCancelIssue() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { key: string; reason: string }) => cancelIssue(apiFetch, v.key, v.reason),
    onSuccess: () => refresh(qc, staleAfter("cancel")),
  });
}

export function useDecideGate() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { gateID: string; decision: Decision; comment: string }) => decide(apiFetch, v.gateID, v.decision, v.comment),
    onSuccess: () => refresh(qc, staleAfter("decide-gate"), true),
  });
}

export function useAnswerQuestion() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { questionID: string; text: string }) => answer(apiFetch, v.questionID, v.text),
    onSuccess: () => refresh(qc, staleAfter("answer"), true),
  });
}

export function useDecideSpec() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { key: string; decision: SpecDecision; comment: string }) => decideSpec(apiFetch, v.key, v.decision, v.comment),
    onSuccess: (_, v) => refresh(qc, staleAfter("decide-spec", v.key)),
  });
}

// useDecideTriage confirms the workflow triage picked, or chooses another (D270).
export function useDecideTriage() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { key: string; workflow: string }) => decideTriage(apiFetch, v.key, v.workflow),
    onSuccess: (_, v) => refresh(qc, staleAfter("decide-triage", v.key)),
  });
}

// useEditSpec saves an issue's spec (D153, D157); a draft's save carries the
// provider's updated_at the page read as base.
export function useEditSpec() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { key: string; spec: string; base?: string }) => editSpec(apiFetch, v.key, v.spec, v.base),
    onSuccess: (_, v) => refresh(qc, staleAfter("edit-spec", v.key)),
  });
}

export function useSteer() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { stepID: string; text: string }) => steer(apiFetch, v.stepID, v.text),
    onSuccess: () => refresh(qc, staleAfter("steer"), true),
  });
}

export function useAbort() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { stepID: string; reason: string }) => abort(apiFetch, v.stepID, v.reason),
    onSuccess: () => refresh(qc, staleAfter("abort"), true),
  });
}

// useSetFlagCleanupDays changes how many days a flag stays at everyone before
// its cleanup issue opens (D154); the project is its key prefix.
export function useSetFlagCleanupDays() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; days: number }) => putProjectSettings(apiFetch, v.project, v.days),
    onSuccess: () => refresh(qc, staleAfter("project-settings")),
  });
}

// useSetRoleSize sets the pod size of a role's steps in a project, which the
// server checks against the platform's cap, or with a null size takes the role
// back to the chart's (M21, D276); the project is its key prefix.
export function useSetRoleSize() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; role: string; size: RoleSize | null }) => {
      const url = `/api/projects/${encodeURIComponent(v.project)}/sizes/${encodeURIComponent(v.role)}`;
      return v.size === null ? jsonRequest<RoleSizes>(apiFetch, url, "DELETE") : jsonRequest<RoleSizes>(apiFetch, url, "PUT", v.size);
    },
    onSuccess: (_s, v) => refresh(qc, [keys.roleSizes(v.project), ["project-settings"]]),
  });
}

// useSetProjectMember sets a person's role in a project (which adds them when
// they are not a member), or removes them with a null role (D187); the project
// is its key prefix.
export function useSetProjectMember() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; userID: string; role: string | null }) => putProjectMember(apiFetch, v.project, v.userID, v.role),
    onSuccess: () => refresh(qc, staleAfter("project-member")),
  });
}

// useLinkProjectRepository, useUnlinkProjectRepository and
// useOrderProjectRepositories change which repositories a project has and in
// what order (M15, D172); the project is its key prefix. Admin only.
export function useLinkProjectRepository() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; repositoryID: string }) => linkRepository(apiFetch, v.project, v.repositoryID),
    onSuccess: () => refresh(qc, staleAfter("project-repositories")),
  });
}

export function useUnlinkProjectRepository() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; repositoryID: string }) => unlinkRepository(apiFetch, v.project, v.repositoryID),
    onSuccess: () => refresh(qc, staleAfter("project-repositories")),
  });
}

export function useOrderProjectRepositories() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; ids: string[] }) => orderRepositories(apiFetch, v.project, v.ids),
    onSuccess: () => refresh(qc, staleAfter("project-repositories")),
  });
}

// useRenameProject and useDeleteProject change a project from Settings >
// Projects (D183); the project is its key prefix. Admin only.
export function useRenameProject() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; name: string }) => renameProject(apiFetch, v.project, v.name),
    onSuccess: () => refresh(qc, staleAfter("project-admin")),
  });
}

export function useDeleteProject() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (project: string) => deleteProject(apiFetch, project),
    onSuccess: () => refresh(qc, staleAfter("project-admin")),
  });
}

// useResumeFlagRollout starts a flag's rollout again at the step after where
// the flag stands (D161); the project is its key prefix. The rollout's workflow
// opens its first gate a moment after the API answers, so the lists refresh
// once more.
export function useResumeFlagRollout() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; key: string }) => resumeFlagRollout(apiFetch, v.project, v.key),
    onSuccess: () => refresh(qc, staleAfter("resume-flag"), true),
  });
}

// useExtendPreview keeps a preview for the project's ttl from now, and
// useRemovePreview takes it down (M20.1, D264); the project is its key prefix.
export function useExtendPreview() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; key: string }) => extendPreview(apiFetch, v.project, v.key),
    onSuccess: () => refresh(qc, staleAfter("preview")),
  });
}

export function useRemovePreview() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; key: string }) => removePreview(apiFetch, v.project, v.key),
    onSuccess: () => refresh(qc, staleAfter("preview")),
  });
}

// useSaveWorkflows saves a change to a project's workflows and roles (M14,
// D169): the control plane writes it to a branch, opens its change request and
// starts the issue that carries it, which the board and the runs list then show.
export function useSaveWorkflows() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; files: ChangeFile[]; base: string; message: string; repo?: string }) => saveChange(apiFetch, v.project, v.files, v.base, v.message, v.repo),
    onSuccess: () => refresh(qc, staleAfter("save-workflows")),
  });
}

// ---- Git connections & repositories (admin only, M11) ----

export function useCreateConnection() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: {
      name: string;
      provider: GitProviderKind;
      auth_type: ConnectionAuthType;
      base_url: string;
      api_url?: string;
      app_id?: number;
      installation_id?: number;
      username?: string;
      credential: string;
    }) => jsonRequest<GitConnection>(apiFetch, "/api/connections", "POST", v),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.connections });
    },
  });
}

export function useUpdateConnection() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: {
      id: string;
      name: string;
      base_url: string;
      api_url?: string;
      app_id?: number;
      installation_id?: number;
      username?: string;
      credential?: string;
    }) => jsonRequest<GitConnection>(apiFetch, `/api/connections/${encodeURIComponent(v.id)}`, "PATCH", {
      name: v.name,
      base_url: v.base_url,
      api_url: v.api_url ?? "",
      app_id: v.app_id,
      installation_id: v.installation_id,
      username: v.username ?? "",
      credential: v.credential || undefined,
    }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.connections });
      void qc.invalidateQueries({ queryKey: keys.repositories });
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
    },
  });
}

export function useDeleteConnection() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => jsonRequest<void>(apiFetch, `/api/connections/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.connections });
    },
  });
}

export function useTestConnection() {
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<ConnectionTestResult>(apiFetch, `/api/connections/${encodeURIComponent(id)}/test`, "POST"),
  });
}

// Webhooks (M12, D155): both answer per repository and refresh the connections
// and the repositories, which show the last result.
function useWebhookAction(path: "webhook-secret" | "webhooks/register") {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<WebhookResponse>(apiFetch, `/api/connections/${encodeURIComponent(id)}/${path}`, "POST"),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.connections });
      void qc.invalidateQueries({ queryKey: keys.repositories });
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
    },
  });
}

export const useRotateWebhookSecret = () => useWebhookAction("webhook-secret");
export const useRegisterWebhooks = () => useWebhookAction("webhooks/register");

export function useCreateRepository() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: {
      connection_id: string;
      full_name: string;
      clone_url?: string;
      base_branch: string;
      project_name?: string;
      key_prefix: string;
    }) => jsonRequest<Repository>(apiFetch, "/api/repositories", "POST", v),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.repositories });
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
      void qc.invalidateQueries({ queryKey: keys.connections });
      void qc.invalidateQueries({ queryKey: keys.projects });
    },
  });
}

export function useUpdateRepository() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { id: string; connection_id?: string; clone_url?: string; base_branch: string }) =>
      jsonRequest<Repository>(apiFetch, `/api/repositories/${encodeURIComponent(v.id)}`, "PATCH", {
        connection_id: v.connection_id || undefined,
        clone_url: v.clone_url || undefined,
        base_branch: v.base_branch,
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.repositories });
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
      void qc.invalidateQueries({ queryKey: keys.projects });
    },
  });
}

export function useDeleteRepository() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => jsonRequest<void>(apiFetch, `/api/repositories/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.repositories });
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
      void qc.invalidateQueries({ queryKey: keys.connections });
      void qc.invalidateQueries({ queryKey: keys.projects });
    },
  });
}

// ---- Model providers (admin only, M14, D166) ----
// A save answers with whether the gateway serves the models now; a provider is
// kept even when it does not, so the page shows gateway_error.

// What a provider's change makes stale: its own list, and the model pickers
// that list what the providers serve.
export const providersStale: QueryKey[] = [keys.modelProviders, keys.models];

export function useCreateProvider() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: ProviderRequest) => jsonRequest<ProviderWrite>(apiFetch, "/api/providers", "POST", v),
    onSuccess: () => refresh(qc, providersStale),
  });
}

export function useUpdateProvider() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ...body }: ProviderRequest & { id: string }) =>
      jsonRequest<ProviderWrite>(apiFetch, `/api/providers/${encodeURIComponent(id)}`, "PUT", body),
    onSuccess: () => refresh(qc, providersStale),
  });
}

// The models a provider's own API offers, with the efforts, windows and prices
// the catalogs know (D170). A mutation, not a query: it spends a call on the
// provider with a key a person just typed, so it runs on request.
export function useDiscoverModels() {
  return useMutation({
    mutationFn: (v: DiscoverRequest) => jsonRequest<DiscoverResponse>(apiFetch, "/api/providers/discover", "POST", v),
  });
}

// What the catalogs know of a model id the provider did not list.
export function useLookupModel() {
  return useMutation({
    mutationFn: (v: { kind: ProviderKind; id: string }) => jsonRequest<LookupResponse>(apiFetch, "/api/providers/lookup", "POST", v),
  });
}

export function useDeleteProvider() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => jsonRequest<ProviderDelete>(apiFetch, `/api/providers/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => refresh(qc, providersStale),
  });
}

// ---- Driver credentials (admin only, M17, D207) ----
// The secret goes up on create and rotate and never comes back, only its hint.

const driverCredentialsStale: QueryKey[] = [keys.driverCredentials];

export function useCreateDriverCredential() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: DriverCredentialRequest) => jsonRequest<DriverCredential>(apiFetch, "/api/driver-credentials", "POST", v),
    onSuccess: () => refresh(qc, driverCredentialsStale),
  });
}

export function useUpdateDriverCredential() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ...body }: DriverCredentialRequest & { id: string }) =>
      jsonRequest<DriverCredential>(apiFetch, `/api/driver-credentials/${encodeURIComponent(id)}`, "PUT", body),
    onSuccess: () => refresh(qc, driverCredentialsStale),
  });
}

export function useDeleteDriverCredential() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => jsonRequest<{ deleted: string }>(apiFetch, `/api/driver-credentials/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => refresh(qc, driverCredentialsStale),
  });
}

// ---- Verify (M20, D250, D252) ----
// A person with verify.run starts a run of a target; a person with project
// settings keeps its credentials. A credential's secret goes up on create and
// rotate and never comes back, only its hint.

export function useStartVerifyRun() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; target: string }) => startVerifyRun(apiFetch, v.project, v.target),
    onSuccess: (_run, v) => refresh(qc, [keys.verify(v.project), keys.runs], true),
  });
}

export function useStartVerifyMap() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; kind: "map" | "maintain" }) => startVerifyMap(apiFetch, v.project, v.kind),
    onSuccess: (_issue, v) => refresh(qc, [keys.verify(v.project)], true),
  });
}

const verifyCredentialsBase = (project: string) => `/api/projects/${encodeURIComponent(project)}/verify/credentials`;

export function useCreateVerifyCredential() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string } & VerifyCredentialRequest) => {
      const { project, ...body } = v;
      return jsonRequest<VerifyCredential>(apiFetch, verifyCredentialsBase(project), "POST", body);
    },
    onSuccess: (_c, v) => refresh(qc, [keys.verifyCredentials(v.project)]),
  });
}

export function useRotateVerifyCredential() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; id: string; secret: string }) =>
      jsonRequest<VerifyCredential>(apiFetch, `${verifyCredentialsBase(v.project)}/${encodeURIComponent(v.id)}`, "PUT", { secret: v.secret }),
    onSuccess: (_c, v) => refresh(qc, [keys.verifyCredentials(v.project)]),
  });
}

export function useDeleteVerifyCredential() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { project: string; id: string }) =>
      jsonRequest<{ deleted: string }>(apiFetch, `${verifyCredentialsBase(v.project)}/${encodeURIComponent(v.id)}`, "DELETE"),
    onSuccess: (_c, v) => refresh(qc, [keys.verifyCredentials(v.project)]),
  });
}

// ---- Issue trackers (admin only, M19, D213, D232) ----
// Tokens and OAuth client secrets go up on create and rotate and never come back.

const trackersStale: QueryKey[] = [keys.trackers];

export function useCreateTracker() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: TrackerRequest) => jsonRequest<TrackerConnection>(apiFetch, "/api/trackers", "POST", v),
    onSuccess: () => refresh(qc, trackersStale),
  });
}

export function useUpdateTracker() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ id, ...body }: { id: string; name?: string; base_url?: string; username?: string; credential?: string }) =>
      jsonRequest<TrackerConnection>(apiFetch, `/api/trackers/${encodeURIComponent(id)}`, "PATCH", body),
    onSuccess: () => refresh(qc, trackersStale),
  });
}

export function useDeleteTracker() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => jsonRequest<void>(apiFetch, `/api/trackers/${encodeURIComponent(id)}`, "DELETE"),
    onSuccess: () => refresh(qc, trackersStale),
  });
}

// A test keeps who the connection acts as, so the list refreshes.
export function useTestTracker() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => jsonRequest<TrackerTestResult>(apiFetch, `/api/trackers/${encodeURIComponent(id)}/test`, "POST"),
    onSuccess: () => refresh(qc, trackersStale),
  });
}

// Registering a connection's webhooks (D238) answers per scope and updates the
// connection's webhook error and expiry, so the list refreshes either way.
export function useRegisterTrackerWebhooks() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) =>
      jsonRequest<TrackerWebhookResult>(apiFetch, `/api/trackers/${encodeURIComponent(id)}/webhooks/register`, "POST"),
    onSettled: () => {
      void refresh(qc, trackersStale);
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
    },
  });
}

// The signing secret an administrator copies from Linear's OAuth app (D241).
export function useSetTrackerWebhookSecret() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ id, secret }: { id: string; secret: string }) =>
      jsonRequest<void>(apiFetch, `/api/trackers/${encodeURIComponent(id)}/webhook-secret`, "PUT", { secret }),
    onSuccess: () => {
      void refresh(qc, trackersStale);
      void qc.invalidateQueries({ queryKey: keys.settingsChanges });
    },
  });
}

export function useSaveTrackerOAuthApp() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ kind, ...body }: { kind: TrackerKind; client_id: string; client_secret?: string }) =>
      jsonRequest<TrackerOAuthApp>(apiFetch, `/api/tracker-oauth-apps/${kind}`, "PUT", body),
    onSuccess: () => refresh(qc, [keys.trackers]),
  });
}

export function useDeleteTrackerOAuthApp() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (kind: TrackerKind) => jsonRequest<void>(apiFetch, `/api/tracker-oauth-apps/${kind}`, "DELETE"),
    onSuccess: () => refresh(qc, [keys.trackers]),
  });
}

// A project's tracker (admin only): a null connection is its primary repository's git host.
export function useSetProjectTracker() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ project, ...body }: { project: string; connection_id: string | null; scope: string; filter: string }) =>
      jsonRequest<ProjectTracker>(apiFetch, `/api/projects/${encodeURIComponent(project)}/tracker`, "PUT", body),
    onSuccess: (_, v) => refresh(qc, [keys.projectTracker(v.project), keys.projectSettings(v.project), keys.trackers]),
  });
}

// useRevertIssue reverts a merged issue's change request through the merge
// queue, with why (D228).
export function useRevertIssue() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ key, reason }: { key: string; reason: string }) => revertIssue(apiFetch, key, reason),
    onSuccess: () => refresh(qc, staleAfter("revert"), true),
  });
}
