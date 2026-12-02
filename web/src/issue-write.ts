// Writing an issue from the board or an issue page (M15, D174): the form's
// rules, which issues can be a parent or a blocker, and the write itself. The
// control plane writes the issue to the project's primary repository on its git
// host and keeps it at once as a draft; nothing written starts by itself.

import { isFinished, type IssueDetail, type IssueSummary, type Project } from "@/issues";

export const NEW_ISSUE_TYPES = ["task", "story", "epic", "bug"] as const;
export type NewIssueType = (typeof NEW_ISSUE_TYPES)[number];

export type NewIssue = {
  type: NewIssueType;
  title: string;
  body: string;
  parent_key?: string;
  blocked_by_keys?: string[];
  labels?: string[];
  // The project's linked repository the change is made in (D189); none leaves it to the project.
  repository?: string;
};

// What a written issue comes back as: the issue page's JSON, with a warning
// when the host took the issue but not its parent or blockers.
export type NewIssueReply = IssueDetail & { warning?: string };

export const TYPE_HELP: Record<NewIssueType, string> = {
  task: "one change, built and merged on its own",
  story: "a user-facing change made of tasks",
  epic: "a goal made of stories",
  bug: "something broken, run through the bug-fix workflow",
};

// parentTypes are the types an issue of type t may sit under (D57): an epic is
// a root, a story sits under an epic, a task or bug under an epic or a story.
export function parentTypes(t: NewIssueType): string[] {
  switch (t) {
    case "story": return ["epic"];
    case "task":
    case "bug": return ["epic", "story"];
    default: return [];
  }
}

// relationsSupported says whether the project's git host keeps a parent and
// blockers on an issue where Frankie reads them back: GitHub does; GitLab has no
// sub-issues here and Frankie reads none of its blockers (D174).
export const relationsSupported = (p: Pick<Project, "provider">): boolean => p.provider === undefined || p.provider === "github";

// writable says whether an issue can be written for the project at all: it needs a repository.
export const canWriteIssues = (p: Pick<Project, "repository">): boolean => !!p.repository;

const onSource = (i: IssueSummary): boolean => !!i.source_ref && !isFinished(i.status);

// parentChoices are the unfinished issues of the project that may be the parent
// of a new issue of type t and exist on the git host.
export function parentChoices(t: NewIssueType, issues: IssueSummary[]): IssueSummary[] {
  const types = parentTypes(t);
  return issues.filter((i) => types.includes(i.type) && onSource(i));
}

// blockerChoices are the unfinished issues that exist on the git host, matching
// filter (a substring of the key or title, any case).
export function blockerChoices(issues: IssueSummary[], filter = ""): IssueSummary[] {
  const f = filter.trim().toLowerCase();
  return issues.filter((i) => onSource(i) && (f === "" || i.key.toLowerCase().includes(f) || i.title.toLowerCase().includes(f)));
}

export const MAX_TITLE = 256;
// What the control plane accepts as a description (store.MaxSpecBytes).
export const MAX_BODY_BYTES = 60000;

// checkNewIssue says what is wrong with a form before it is sent, or null.
export function checkNewIssue(i: Pick<NewIssue, "type" | "title" | "parent_key">): string | null {
  if (i.title.trim() === "") return "Give the issue a title.";
  if ([...i.title.trim()].length > MAX_TITLE) return `The title is longer than ${MAX_TITLE} characters.`;
  if (i.parent_key && parentTypes(i.type).length === 0) return "An epic is a root: it has no parent.";
  return null;
}

// parseLabels reads a comma separated list into distinct, non-empty labels.
export function parseLabels(text: string): string[] {
  const out: string[] = [];
  for (const raw of text.split(",")) {
    const l = raw.trim();
    if (l !== "" && !out.some((o) => o.toLowerCase() === l.toLowerCase())) out.push(l);
  }
  return out;
}

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// createIssue writes the issue through POST /api/projects/{prefix}/issues.
export async function createIssue(fetchFn: Fetch, keyPrefix: string, issue: NewIssue): Promise<NewIssueReply> {
  const err = checkNewIssue(issue);
  if (err) throw new Error(err);
  const r = await fetchFn(`/api/projects/${encodeURIComponent(keyPrefix)}/issues`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ...issue, title: issue.title.trim() }),
  });
  if (r.status !== 201) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return r.json() as Promise<NewIssueReply>;
}
