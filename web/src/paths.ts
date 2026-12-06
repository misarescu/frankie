// The app's path URLs (D141). Pages, links, breadcrumbs and the domain
// modules' hrefs build them here, so a URL is spelled in one place; the
// router (router.tsx) declares the same paths with typed search params.

export type IssueTab = "overview" | "runs" | "issues" | "activity";
// The board shows lanes by default (D225); the list and the graph are asked for.
export type BoardView = "lanes" | "list" | "graph";
export type RunsFilter = "active" | "failed";
export type ApprovalKind = "gate" | "question" | "spec" | "plan" | "triage";

const enc = encodeURIComponent;

const query = (params: Record<string, string | number | undefined>): string => {
  const q = Object.entries(params).filter(([, v]) => v !== undefined && v !== "");
  return q.length ? `?${q.map(([k, v]) => `${k}=${enc(String(v))}`).join("&")}` : "";
};

export const paths = {
  board: (project: string, s: { view?: BoardView; finished?: 1 } = {}) =>
    `/projects/${enc(project)}/board${query({ view: s.view === "lanes" ? undefined : s.view, finished: s.finished })}`,
  backlog: (project: string) => `/projects/${enc(project)}/backlog`,
  runs: (project: string, status?: RunsFilter) => `/projects/${enc(project)}/runs${query({ status })}`,
  releases: (project: string) => `/projects/${enc(project)}/releases`,
  queue: (project: string) => `/projects/${enc(project)}/queue`,
  previews: (project: string) => `/projects/${enc(project)}/previews`,
  flags: (project: string) => `/projects/${enc(project)}/flags`,
  verify: (project: string) => `/projects/${enc(project)}/verify`,
  verifyRun: (id: string, anchor?: string) => `/verify-runs/${enc(id)}${anchor ? `#${anchor}` : ""}`,
  workflows: (project: string, s: { workflow?: string; role?: string; view?: "code"; step?: string; file?: string; repo?: string } = {}) =>
    `/projects/${enc(project)}/workflows${query({ workflow: s.role ? undefined : s.workflow, role: s.role, view: s.view, step: s.view ? undefined : s.step, file: s.view ? s.file : undefined, repo: s.repo })}`,
  projectSettings: (project: string) => `/projects/${enc(project)}/settings`,
  issue: (key: string, tab?: IssueTab) => `/issues/${enc(key)}${query({ tab: tab === "overview" ? undefined : tab })}`,
  run: (id: string, step?: string) => `/runs/${enc(id)}${query({ step })}`,
  release: (id: string) => `/releases/${enc(id)}`,
  approvals: (kind?: ApprovalKind) => `/approvals${query({ kind })}`,
  login: (s: { next?: string; error?: string } = {}) => `/login${query({ next: s.next, error: s.error })}`,
  invite: (token: string) => `/invite/${enc(token)}`,
  account: () => `/settings/account`,
  users: () => `/settings/users`,
  roles: () => `/settings/roles`,
  projects: () => `/settings/projects`,
  connections: () => `/settings/connections`,
  providers: () => `/settings/providers`,
  driverCredentials: () => `/settings/driver-credentials`,
  trackers: () => `/settings/trackers`,
};
