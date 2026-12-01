// The repositories linked to a project, in the project's declared order
// (M15, D172): listed, linked, unlinked and ordered in the project's settings.

import type { GitProviderKind, Repository } from "./connections";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// A repository linked to a project, as the project list carries it.
export type ProjectRepo = {
  id: string;
  full_name: string;
  base_branch: string;
  provider?: GitProviderKind;
  primary: boolean;
  position: number;
};

// linkable is the registered repositories a project can still link: the ones
// no project has (a repository belongs to one project), by name.
export function linkable(all: Repository[]): Repository[] {
  return all.filter((r) => !r.project_id).sort((a, b) => a.full_name.localeCompare(b.full_name));
}

// moved is the order of a project's repositories after the one at index
// moves one place up (-1) or down (+1); the same order when it cannot.
export function moved(repos: ProjectRepo[], index: number, by: -1 | 1): string[] {
  const ids = repos.map((r) => r.id);
  const to = index + by;
  if (index < 0 || index >= ids.length || to < 0 || to >= ids.length) return ids;
  [ids[index], ids[to]] = [ids[to]!, ids[index]!];
  return ids;
}

async function send<T>(fetchFn: Fetch, project: string, path: string, method: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(body);
  }
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}/repositories${path}`, init);
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as T;
}

// linkRepository links a registered repository last in the project's order.
export function linkRepository(fetchFn: Fetch, project: string, repositoryID: string): Promise<unknown> {
  return send(fetchFn, project, "", "POST", { repository_id: repositoryID });
}

// unlinkRepository unlinks a repository that is not the primary.
export function unlinkRepository(fetchFn: Fetch, project: string, repositoryID: string): Promise<unknown> {
  return send(fetchFn, project, `/${encodeURIComponent(repositoryID)}`, "DELETE");
}

// orderRepositories sets the order from every linked repository's ID, first to last.
export function orderRepositories(fetchFn: Fetch, project: string, ids: string[]): Promise<unknown> {
  return send(fetchFn, project, "/order", "PUT", { ids });
}
