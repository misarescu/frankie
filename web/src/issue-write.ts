// Writing an issue from the board or an issue page (M15, D174): the form's
// rules, which issues can be a parent or a blocker, and the write itself. The
// control plane writes the issue to the project's primary repository on its git
// host and keeps it at once as a draft; nothing written starts by itself.

import { isFinished, type IssueDetail, type IssueSummary, type Project } from "@/issues";

// The types a new issue can be given (D214): a bug runs its own workflow; the rest
// are labels. A git host keeps them as labels, a tracker with no levels has none.
export const NEW_ISSUE_TYPES = ["issue", "task", "story", "epic", "bug"] as const;
export type NewIssueType = (typeof NEW_ISSUE_TYPES)[number];

// newIssueTypes are the types offered for a project: a git host's issues may
// carry any of them as a label; a tracker's (Jira, Linear) are an issue or a bug.
export function newIssueTypes(p: Pick<Project, "provider">): NewIssueType[] {
  const gitHost = p.provider === undefined || p.provider === "github" || p.provider === "gitlab" || p.provider === "bitbucket";
  return gitHost ? [...NEW_ISSUE_TYPES] : ["issue", "bug"];
}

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
  issue: "An issue is a piece of work, built and merged on its own, or made of sub-issues",
  task: "A task is a label for one change, built and merged on its own",
  story: "A story is a label for a user-facing change, usually made of tasks",
  epic: "An epic is a label for a goal, usually made of stories",
  bug: "A bug is something broken, run through the bug-fix workflow",
};

// relationsSupported says whether the project's git host keeps a parent and
// blockers on an issue where Frankie reads them back: GitHub does; GitLab has no
// sub-issues here and Frankie reads none of its blockers (D174).
export const relationsSupported = (p: Pick<Project, "provider">): boolean => p.provider === undefined || p.provider === "github";

// writable says whether an issue can be written for the project at all: it needs a repository.
export const canWriteIssues = (p: Pick<Project, "repository">): boolean => !!p.repository;

const onSource = (i: IssueSummary): boolean => !!i.source_ref && !isFinished(i.status);

// parentChoices are the unfinished issues of the project that may be the parent
// of a new issue and exist on the git host: any of them, whatever its type (D214).
export function parentChoices(issues: IssueSummary[]): IssueSummary[] {
  return issues.filter(onSource);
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
