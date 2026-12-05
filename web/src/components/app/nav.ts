import { ActivityIcon, ClipboardCheckIcon, CpuIcon, EyeIcon, FlagIcon, FolderKanbanIcon, GitBranchIcon, GitMergeIcon, InboxIcon, KeyRoundIcon, ListChecksIcon, ListTodoIcon, PlugIcon, RocketIcon, SettingsIcon, ShieldCheckIcon, SquareKanbanIcon, UsersIcon, WorkflowIcon, type LucideIcon } from "lucide-react";
import type { RunSummary } from "@/events";
import { keyPrefix, type Project } from "@/issues";
import { paths } from "@/paths";

export type NavID = "board" | "backlog" | "runs" | "approvals" | "queue" | "releases" | "verify" | "previews" | "flags" | "workflows" | "project-settings" | "account" | "users" | "roles" | "projects" | "connections" | "trackers" | "providers" | "driver-credentials";

// The sidebar's main pages, with the icons the palette shows them with too.
export const navItems: { id: NavID; label: string; icon: LucideIcon; href: (project: string | undefined) => string }[] = [
  { id: "board", label: "Board", icon: SquareKanbanIcon, href: (p) => (p ? paths.board(p) : "/") },
  { id: "backlog", label: "Backlog", icon: ListTodoIcon, href: (p) => (p ? paths.backlog(p) : "/") },
  { id: "runs", label: "Runs", icon: ActivityIcon, href: (p) => (p ? paths.runs(p) : "/") },
  { id: "approvals", label: "Approvals", icon: InboxIcon, href: () => paths.approvals() },
  { id: "queue", label: "Merge queue", icon: GitMergeIcon, href: (p) => (p ? paths.queue(p) : "/") },
  { id: "releases", label: "Releases", icon: RocketIcon, href: (p) => (p ? paths.releases(p) : "/") },
  { id: "verify", label: "Verify", icon: ClipboardCheckIcon, href: (p) => (p ? paths.verify(p) : "/") },
  { id: "previews", label: "Previews", icon: EyeIcon, href: (p) => (p ? paths.previews(p) : "/") },
  { id: "flags", label: "Flags", icon: FlagIcon, href: (p) => (p ? paths.flags(p) : "/") },
  { id: "workflows", label: "Workflows", icon: WorkflowIcon, href: (p) => (p ? paths.workflows(p) : "/") },
  { id: "project-settings", label: "Project settings", icon: SettingsIcon, href: (p) => (p ? paths.projectSettings(p) : "/") },
];

export const settingsNavItems: { id: "account" | "users" | "roles" | "projects" | "connections" | "trackers" | "providers" | "driver-credentials"; label: string; menuLabel?: string; icon: LucideIcon; href: string; adminOnly?: boolean }[] = [
  { id: "account", label: "Account", menuLabel: "Account & API tokens", icon: KeyRoundIcon, href: paths.account() },
  { id: "projects", label: "Projects", icon: FolderKanbanIcon, href: paths.projects(), adminOnly: true },
  { id: "connections", label: "Git connections", icon: GitBranchIcon, href: paths.connections(), adminOnly: true },
  { id: "trackers", label: "Issue trackers", icon: ListChecksIcon, href: paths.trackers(), adminOnly: true },
  { id: "providers", label: "Model providers", icon: CpuIcon, href: paths.providers() },
  { id: "driver-credentials", label: "Driver credentials", icon: PlugIcon, href: paths.driverCredentials() },
  { id: "users", label: "Users", menuLabel: "Users & invites", icon: UsersIcon, href: paths.users(), adminOnly: true },
  { id: "roles", label: "Roles", icon: ShieldCheckIcon, href: paths.roles(), adminOnly: true },
];

// switchProjectHref is where picking another project goes: the same page
// of that project, with its view and filter, when the page is a project's
// (board, runs, merge queue, releases, flags, workflows, settings); else that project's board.
export function switchProjectHref(href: string, project: string): string {
  const m = /^\/projects\/[^/?#]+(\/[^?#]*)?([?#].*)?$/.exec(href);
  if (!m?.[1] || m[1] === "/") return paths.board(project);
  return `/projects/${encodeURIComponent(project)}${m[1]}${m[2] ?? ""}`;
}

// PhoneTab is a tab of the bar at the foot of a phone's screen (D225): the
// account menu and the four pages a person checks most.
export type PhoneTab = "account" | "board" | "approvals" | "queue" | "releases";

// phoneTab is the tab a path lights up: an issue, a run and the runs and
// backlog are the board's; a release the releases'; settings the account's.
// Other pages (flags, workflows, project settings) light none.
export function phoneTab(path: string): PhoneTab | undefined {
  const a = activeNav(path);
  if (a === "board" || a === "runs" || a === "backlog") return "board";
  if (a === "approvals" || a === "queue" || a === "releases") return a;
  if (path.startsWith("/settings/")) return "account";
  return undefined;
}

// activeNav is the sidebar entry a path belongs to: an issue is on the
// board, a run with the runs, a release with the releases.
export function activeNav(path: string): NavID | undefined {
  if (/^\/projects\/[^/]+\/board/.test(path) || path.startsWith("/issues/")) return "board";
  if (/^\/projects\/[^/]+\/backlog/.test(path)) return "backlog";
  if (/^\/projects\/[^/]+\/runs/.test(path) || path.startsWith("/runs/")) return "runs";
  if (/^\/projects\/[^/]+\/queue/.test(path)) return "queue";
  if (/^\/projects\/[^/]+\/releases/.test(path) || path.startsWith("/releases/")) return "releases";
  if (/^\/projects\/[^/]+\/verify/.test(path) || path.startsWith("/verify-runs/")) return "verify";
  if (/^\/projects\/[^/]+\/previews/.test(path)) return "previews";
  if (/^\/projects\/[^/]+\/flags/.test(path)) return "flags";
  if (/^\/projects\/[^/]+\/workflows/.test(path)) return "workflows";
  if (/^\/projects\/[^/]+\/settings/.test(path)) return "project-settings";
  if (path.startsWith("/approvals")) return "approvals";
  if (path.startsWith("/settings/account")) return "account";
  if (path.startsWith("/settings/projects")) return "projects";
  if (path.startsWith("/settings/connections")) return "connections";
  if (path.startsWith("/settings/trackers")) return "trackers";
  if (path.startsWith("/settings/providers")) return "providers";
  if (path.startsWith("/settings/driver-credentials")) return "driver-credentials";
  if (path.startsWith("/settings/users")) return "users";
  if (path.startsWith("/settings/roles")) return "roles";
  return undefined;
}

// PageEntity is what a path shows that belongs to one project: a project's
// page, an issue (by its key's prefix), a run, a release or a Verify run
// (whose project is known once they load).
export type PageEntity =
  | { kind: "project" | "issue"; prefix: string }
  | { kind: "run" | "release" | "verify-run"; id: string };

export function pageEntity(path: string): PageEntity | undefined {
  const m = /^\/(projects|issues|runs|releases|verify-runs)\/([^/?#]+)/.exec(path);
  if (!m?.[2]) return undefined;
  const v = decodeURIComponent(m[2]);
  switch (m[1]) {
    case "projects": return { kind: "project", prefix: v };
    case "issues": return { kind: "issue", prefix: keyPrefix(v) };
    case "runs": return { kind: "run", id: v };
    case "verify-runs": return { kind: "verify-run", id: v };
    default: return { kind: "release", id: v };
  }
}

// entityProject is the key prefix of the project a page's entity belongs
// to: a run's is its issue's, its release's or its preview check's
// repository's (D158); a release's is the project
// it names. Undefined while what it takes has not loaded, or for a project
// Frankie does not have.
export function entityProject(e: PageEntity | undefined, projects: Pick<Project, "name" | "key_prefix">[],
  loaded: { run?: Pick<RunSummary, "IssueKey" | "ReleaseID" | "PreviewCheckRepo">; release?: { project: string }; verifyRun?: { project: string } } = {}): string | undefined {
  const byPrefix = (p: string) => projects.find((x) => x.key_prefix === p)?.key_prefix;
  const byName = (n: string | undefined) => projects.find((x) => x.name === n)?.key_prefix;
  if (!e) return undefined;
  if (e.kind === "project" || e.kind === "issue") return byPrefix(e.prefix);
  if (e.kind === "run" && loaded.run?.IssueKey) return byPrefix(keyPrefix(loaded.run.IssueKey));
  if (e.kind === "run" && loaded.run?.PreviewCheckRepo) return byName(loaded.run.PreviewCheckRepo);
  if (e.kind === "verify-run" || (e.kind === "run" && loaded.verifyRun)) return byPrefix(loaded.verifyRun?.project ?? "");
  return byName(loaded.release?.project);
}
