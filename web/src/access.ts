// What a new person or an invite gets (M15.2, D187, D188): the deployment
// administrator flag and a role in each project they may see. People start
// with no project, so a form holds only the projects someone ticked.

import type { ProjectRoleRow } from "./api/mutations";

// Access is the form's state: the project key prefixes ticked, each with its role.
export type Access = { admin: boolean; projects: Record<string, string> };

export const noAccess: Access = { admin: false, projects: {} };

// toggleProject ticks a project with a role (the default one when it has none
// yet), or unticks it.
export function toggleProject(a: Access, project: string, on: boolean, defaultRole: string): Access {
  const projects = { ...a.projects };
  if (on) projects[project] = projects[project] ?? defaultRole;
  else delete projects[project];
  return { ...a, projects };
}

export function setProjectRole(a: Access, project: string, role: string): Access {
  return { ...a, projects: { ...a.projects, [project]: role } };
}

// accessRows is what the API takes: the ticked projects, sorted by key.
export function accessRows(a: Access): ProjectRoleRow[] {
  return Object.entries(a.projects).sort(([x], [y]) => x.localeCompare(y)).map(([project, role]) => ({ project, role }));
}

// accessNote says what the form will do that may not be meant, or "". An
// administrator needs no projects; anyone else without one signs in and sees
// nothing, which is allowed but easy to do by mistake, so it is said.
export function accessNote(a: Access): string {
  if (a.admin) return "An administrator sees and manages every project, whatever is ticked.";
  if (Object.keys(a.projects).length === 0) return "With no project ticked this person signs in and sees nothing until someone adds them to one.";
  return "";
}

// holdsAll says whether a person holding `held` holds every permission of a
// role. A non-administrator who manages a project's members may only give
// roles they hold all of, and only change or remove people who hold no more
// than they do; the API answers 403 otherwise (D205). An administrator is
// unrestricted.
export function holdsAll(admin: boolean, held: string[], role: { permissions: string[] } | undefined): boolean {
  if (admin) return true;
  if (!role) return false;
  return role.permissions.every((p) => held.includes(p));
}

// The role a new member of a project gets by default: member when it exists.
export function defaultRole(roles: { name: string }[]): string {
  return roles.find((r) => r.name === "member")?.name ?? roles[0]?.name ?? "viewer";
}
