// A person's role in one project (D173): their override there, else their
// deployment role. The members list shows both; a deployment admin or the
// project's admin sets or clears the override.

import { effectiveRole, roleLabel, type Role, type User } from "./auth";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type ProjectMember = {
  user_id: string;
  username: string;
  display_name: string;
  deployment_role: Role;
  // The override in this project, null when the deployment role applies.
  role: Role | null;
  effective_role: Role;
};

// canManageMembers is true for a deployment admin and for the project's admin.
export function canManageMembers(me: Pick<User, "role" | "project_roles"> | null | undefined, project: string): boolean {
  return me?.role === "admin" || effectiveRole(me, project) === "admin";
}

// memberRoleText says which role a person holds in the project and why.
export function memberRoleText(m: Pick<ProjectMember, "deployment_role" | "role">): string {
  if (m.role === null) return `${roleLabel(m.deployment_role)} (deployment role)`;
  if (m.role === m.deployment_role) return `${roleLabel(m.role)} (same as the deployment role)`;
  return `${roleLabel(m.role)} here, ${roleLabel(m.deployment_role)} deployment-wide`;
}

// memberChangeText words a role change in the settings history. The setting
// is "member_role:<username>"; "none" means no override.
export function memberChangeText(setting: string, from: string, to: string): string | undefined {
  const who = setting.startsWith("member_role:") ? setting.slice("member_role:".length) : undefined;
  if (who === undefined) return undefined;
  const word = (v: string) => (v === "none" ? "the deployment role" : v);
  return `${who}'s role changed from ${word(from)} to ${word(to)}`;
}

// putProjectMember sets a person's role in a project (by its key prefix), or
// with a null role clears it.
export async function putProjectMember(fetchFn: Fetch, project: string, userID: string, role: Role | null): Promise<void> {
  const url = `/api/projects/${encodeURIComponent(project)}/members/${encodeURIComponent(userID)}`;
  const r = role === null
    ? await fetchFn(url, { method: "DELETE", credentials: "same-origin" })
    : await fetchFn(url, { method: "PUT", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ role }) });
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
}
