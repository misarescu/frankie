// Roles are named permission sets an administrator defines (M15.2, D188):
// Settings > Roles. The catalogue of permissions is the API's; the UI shows
// what it sends.

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// The permission every role has; the store adds it on save.
export const VIEW_PERMISSION = "project.view";

export type PermissionInfo = { key: string; label: string; description: string };

export type ProjectRole = {
  name: string;
  description: string;
  permissions: string[];
  // admin, member and viewer: editable, but never deleted or renamed.
  preset: boolean;
  // How many project memberships hold the role.
  members: number;
};

export type RolesCatalogue = { permissions: PermissionInfo[]; roles: ProjectRole[] };

// What the role form holds, and what is sent for it.
export type RoleForm = { name: string; description: string; permissions: string[] };

const NAME = /^[a-z][a-z0-9-]{0,31}$/;

// roleNameProblem says why a name cannot be used, or "" when it can. A name
// starts with a letter and has lowercase letters, digits and dashes, 32 at most.
export function roleNameProblem(name: string, taken: string[]): string {
  const n = name.trim();
  if (n === "") return "Enter a name.";
  if (!NAME.test(n)) return "Use a lowercase letter first, then lowercase letters, digits or dashes, up to 32 characters.";
  if (taken.includes(n)) return "Another role has this name.";
  return "";
}

// withView puts project.view first and every other key in the catalogue's
// order, once; keys the catalogue does not know come last.
export function withView(permissions: string[], catalogue: Pick<PermissionInfo, "key">[]): string[] {
  const want = new Set([VIEW_PERMISSION, ...permissions]);
  const order = catalogue.map((p) => p.key).filter((k) => k !== VIEW_PERMISSION);
  const known = order.filter((k) => want.has(k));
  const unknown = [...want].filter((k) => k !== VIEW_PERMISSION && !order.includes(k));
  return [VIEW_PERMISSION, ...known, ...unknown];
}

// togglePermission adds or removes one permission; project.view stays.
export function togglePermission(permissions: string[], key: string, on: boolean, catalogue: Pick<PermissionInfo, "key">[]): string[] {
  if (key === VIEW_PERMISSION) return withView(permissions, catalogue);
  const next = on ? [...permissions, key] : permissions.filter((k) => k !== key);
  return withView(next, catalogue);
}

// roleBody is the JSON the API takes to create or save a role.
export function roleBody(form: RoleForm, catalogue: Pick<PermissionInfo, "key">[]): { name: string; description: string; permissions: string[] } {
  return { name: form.name.trim(), description: form.description.trim(), permissions: withView(form.permissions, catalogue) };
}

// deleteBlocker says why a role cannot be deleted, or "" when it can. The API
// also refuses a role an invite names, which the list does not show.
export function deleteBlocker(role: Pick<ProjectRole, "preset" | "members">): string {
  if (role.preset) return "A preset role can be edited but not deleted.";
  if (role.members > 0) return `${role.members} ${role.members === 1 ? "membership holds" : "memberships hold"} this role; change them first.`;
  return "";
}

// membersText is the member count of a role, e.g. "3 members".
export function membersText(n: number): string {
  return n === 1 ? "1 member" : `${n} members`;
}

// permissionLabels names a role's permissions for a summary, in catalogue order.
export function permissionLabels(permissions: string[], catalogue: PermissionInfo[]): string[] {
  const has = new Set(permissions);
  return catalogue.filter((p) => has.has(p.key)).map((p) => p.label);
}

async function send<T>(fetchFn: Fetch, url: string, method: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(body);
  }
  const r = await fetchFn(url, init);
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  if (r.status === 204) return undefined as T;
  return (await r.json()) as T;
}

export function createRole(fetchFn: Fetch, body: ReturnType<typeof roleBody>): Promise<ProjectRole> {
  return send(fetchFn, "/api/roles", "POST", body);
}

// saveRole saves the role called name; a preset keeps its name.
export function saveRole(fetchFn: Fetch, name: string, body: ReturnType<typeof roleBody>): Promise<ProjectRole> {
  return send(fetchFn, `/api/roles/${encodeURIComponent(name)}`, "PUT", body);
}

export function deleteRole(fetchFn: Fetch, name: string): Promise<void> {
  return send(fetchFn, `/api/roles/${encodeURIComponent(name)}`, "DELETE");
}
