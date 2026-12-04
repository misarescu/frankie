// The backlog (D225, D227): a project's drafts, searched, filtered by whether
// their spec is written and sorted, and the bulk actions on them.

import { matchesQuery } from "./board";
import { post, type Fetch, type IssueSummary } from "./issues";

export type BacklogSortKey = "key" | "title" | "spec" | "age";
export type BacklogSort = { key: BacklogSortKey; dir: 1 | -1 };
export type SpecFilter = "any" | "none" | "written";

// BacklogRow is a draft with its age in whole days.
export type BacklogRow = { issue: IssueSummary; age: number };

const DAY = 24 * 60 * 60 * 1000;

// ageDays is how many whole days ago an issue was created; 0 when unknown.
export function ageDays(createdAt: string | undefined, now: number): number {
  const t = createdAt ? Date.parse(createdAt) : NaN;
  return Number.isNaN(t) ? 0 : Math.max(0, Math.floor((now - t) / DAY));
}

// drafts are the backlog's issues: drafts that do the work themselves, not
// epics or parents, which group what is under them.
export function drafts(issues: IssueSummary[]): IssueSummary[] {
  const parents = new Set(issues.flatMap((i) => (i.parent ? [i.parent] : [])));
  return issues.filter((i) => i.status === "draft" && i.type !== "epic" && !parents.has(i.key));
}

// backlogRows is what the backlog table shows, in the order asked for; ties
// go by key.
export function backlogRows(issues: IssueSummary[], opts: { query?: string; spec?: SpecFilter; sort: BacklogSort; now: number }): BacklogRow[] {
  const rows = drafts(issues)
    .filter((i) => matchesQuery(i, opts.query ?? ""))
    .filter((i) => opts.spec === "written" ? i.has_spec : opts.spec === "none" ? !i.has_spec : true)
    .map((issue) => ({ issue, age: ageDays(issue.created_at, opts.now) }));
  const cmp = (a: BacklogRow, b: BacklogRow): number => {
    switch (opts.sort.key) {
      case "key": return a.issue.number - b.issue.number;
      case "title": return a.issue.title.localeCompare(b.issue.title);
      case "spec": return Number(!!a.issue.has_spec) - Number(!!b.issue.has_spec);
      case "age": return a.age - b.age;
    }
  };
  return rows.sort((a, b) => cmp(a, b) * opts.sort.dir || a.issue.number - b.issue.number);
}

// nextSort is the sort after a click on a column: the same column flips its
// direction, another starts ascending.
export const nextSort = (s: BacklogSort, key: BacklogSortKey): BacklogSort =>
  s.key === key ? { key, dir: s.dir === 1 ? -1 : 1 } : { key, dir: 1 };

export type BacklogReply = { changed: string[]; kept?: string; warning?: string };

// markReady approves drafts' specs as written and makes them ready (D227).
export const markReady = (fetchFn: Fetch, keys: string[]): Promise<BacklogReply> => post<BacklogReply>(fetchFn, "/api/issues/ready", { keys });

// archiveDrafts cancels drafts; their provider issues close to match (D227).
export const archiveDrafts = (fetchFn: Fetch, keys: string[]): Promise<BacklogReply> => post<BacklogReply>(fetchFn, "/api/issues/archive", { keys });

// mergeDuplicates keeps the oldest draft and cancels the others as its
// duplicates, telling the kept issue at its git host (D227).
export const mergeDuplicates = (fetchFn: Fetch, keys: string[]): Promise<BacklogReply> =>
  post<BacklogReply>(fetchFn, "/api/issues/merge-duplicates", { keys });

// backlogDone says what a backlog action did, for the page's notice.
export function backlogDone(action: "ready" | "merge" | "archive", r: BacklogReply): string {
  const list = r.changed.join(", ");
  const n = r.changed.length;
  switch (action) {
    case "ready": return `${n === 1 ? "Marked" : `Marked ${n}`} ready: ${list}.`;
    case "archive": return `Archived ${list}.`;
    case "merge": return `Merged ${list} into ${r.kept}.${r.warning ? ` ${r.warning}` : ""}`;
  }
}
