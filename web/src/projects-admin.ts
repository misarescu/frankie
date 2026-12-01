// Seeing, renaming and deleting projects (D181): Settings > Projects.

import type { Project } from "./issues";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// What deleting a project would remove and what stops it, as the API answers.
export type ProjectDeletion = {
  // The work in progress that refuses the delete; empty when it can go.
  blockers: string[];
  issues: number;
  repositories: number;
};

// A project's name is 1 to 100 characters once trimmed.
export const MAX_PROJECT_NAME = 100;

// nameProblem says why a name cannot be saved, or "" when it can. The key
// prefix is fixed, so only the display name is edited.
export function nameProblem(name: string, current: string, others: Project[]): string {
  const n = name.trim();
  if (n === "") return "Enter a name.";
  if ([...n].length > MAX_PROJECT_NAME) return `A name is at most ${MAX_PROJECT_NAME} characters.`;
  if (n !== current && others.some((p) => p.name === n)) return "Another project has this name.";
  return "";
}

// issuesText is the open and total issues of a project, e.g. "2 open of 14".
export function issuesText(p: Pick<Project, "issue_count" | "open_issues">): string {
  const total = p.issue_count ?? 0;
  if (total === 0) return "None";
  return `${p.open_issues ?? 0} open of ${total}`;
}

// deleteSummary says what the delete dialog asks: what goes and what stays,
// or what must finish first.
export function deleteSummary(p: Pick<Project, "name" | "repositories">, d: ProjectDeletion): string {
  if (d.blockers.length > 0) return `${p.name} cannot be deleted while it has ${d.blockers.join(", ")}.`;
  const issues = d.issues === 0 ? "It has no issues" : `Its ${d.issues} ${d.issues === 1 ? "issue" : "issues"}, with their runs, change requests, releases and flags, are deleted`;
  const repos = d.repositories === 0
    ? ""
    : ` Its ${d.repositories === 1 ? "repository stays" : `${d.repositories} repositories stay`} registered, linked to no project.`;
  return `${issues}.${repos}`;
}

async function send<T>(fetchFn: Fetch, project: string, method: string, path = "", body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(body);
  }
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}${path}`, init);
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  if (r.status === 204) return undefined as T;
  return (await r.json()) as T;
}

// renameProject sets the display name of a project (by its key prefix).
export function renameProject(fetchFn: Fetch, project: string, name: string): Promise<{ id: string; name: string; key_prefix: string }> {
  return send(fetchFn, project, "PATCH", "", { name: name.trim() });
}

// deleteProject deletes a project; the API answers 409 while work of it is in progress.
export function deleteProject(fetchFn: Fetch, project: string): Promise<void> {
  return send(fetchFn, project, "DELETE");
}

// getProjectDeletion reads what a delete would do, without making it.
export function getProjectDeletion(fetchFn: Fetch, project: string): Promise<ProjectDeletion> {
  return send(fetchFn, project, "GET", "/deletion");
}
