// The board (M5, M9): which rows of a project's issue tree show, what each
// issue waits for, and the summary strip over them.

import type { Approval } from "./approvals";
import type { RunSummary } from "./events";
import type { Step } from "./steps";
import { canStop, isFinished, keyPrefix, tree, type IssueSummary, type Project } from "./issues";
import { paths } from "./paths";
import type { Question } from "./questions";
import type { ReleaseSummary } from "./releases";
import type { PlanInbox } from "./plan";
import type { TriageInbox } from "./triage";
import type { Spec } from "./specs";

// BoardRow is one row of the board: an issue at its depth, and how many of
// its sub-issues show (the row's toggle folds them).
export type BoardRow = { issue: IssueSummary; depth: number; children: number };

// boardRows is the tree the board shows: finished issues hidden unless asked
// for (a finished parent stays while something under it shows), and the
// subtrees of collapsed issues folded away.
export function boardRows(issues: IssueSummary[], opts: { finished: boolean; collapsed?: ReadonlySet<string> }): BoardRow[] {
  const rows = tree(issues, (i) => !opts.finished && isFinished(i.status));
  const out: BoardRow[] = [];
  let foldedBelow = Infinity; // the depth of the collapsed row whose subtree is skipped
  rows.forEach((r, n) => {
    let children = 0;
    for (let m = n + 1; m < rows.length && rows[m]!.depth > r.depth; m++) if (rows[m]!.depth === r.depth + 1) children++;
    if (r.depth > foldedBelow) return;
    foldedBelow = opts.collapsed?.has(r.issue.key) && children > 0 ? r.depth : Infinity;
    out.push({ issue: r.issue, depth: r.depth, children });
  });
  return out;
}

// Inbox is what waits for a person across projects: the approvals inbox.
export type Inbox = { approvals: Approval[]; questions: Question[]; specs: Spec[]; plans?: PlanInbox[]; triage?: TriageInbox[] };

// WaitPart is one thing an issue waits for: an issue that must finish first,
// or a person, linked to where they act.
export type WaitPart = { kind: "issue"; key: string } | { kind: "person"; text: string; href: string; external?: boolean };

// waitsFor says what keeps an issue from moving on: its dependencies not
// finished yet, then a person when the inbox holds something for it (a gate,
// a question, a refined spec) or its run left a change request to review.
export function waitsFor(i: IssueSummary, byKey: ReadonlyMap<string, IssueSummary>, inbox: Inbox | undefined): WaitPart[] {
  if (isFinished(i.status)) return [];
  const out: WaitPart[] = i.depends_on
    .filter((d) => { const dep = byKey.get(d); return !dep || !isFinished(dep.status); })
    .map((key) => ({ kind: "issue", key }));
  if (inbox?.approvals.some((a) => a.issue_key === i.key)) out.push({ kind: "person", text: "a gate decision", href: paths.approvals("gate") });
  if (inbox?.questions.some((q) => q.issue_key === i.key)) out.push({ kind: "person", text: "an answer", href: paths.approvals("question") });
  if (inbox?.specs.some((s) => s.key === i.key)) out.push({ kind: "person", text: "spec approval", href: paths.approvals("spec") });
  if (inbox?.plans?.some((p) => p.key === i.key)) out.push({ kind: "person", text: "plan approval", href: paths.approvals("plan") });
  if (inbox?.triage?.some((t) => t.key === i.key)) out.push({ kind: "person", text: "a workflow choice", href: paths.approvals("triage") });
  const waiting = out.some((p) => p.kind === "person");
  if (!waiting && i.status === "awaiting_human" && i.change_request?.status === "open") {
    out.push({ kind: "person", text: `review of #${i.change_request.number}`, href: i.change_request.url, external: true });
  }
  return out;
}

// waiting is undefined until the inbox, the runs and the releases have all
// answered: a count missing its release gates would read low, then jump.
export type BoardSummary = { running: number; waiting: number | undefined; merged: number; spent: number };

// boardSummary is the strip above the board: the issues with a run going
// (leaves: a parent is running while any issue under it is), what waits for
// a person in the project (its issues' gates, questions and specs, and its
// releases' gates), the issues merged, and what every issue spent.
export function boardSummary(project: Project, issues: IssueSummary[], inbox: Inbox | undefined,
  releaseRuns: { runs: RunSummary[]; releases: ReleaseSummary[] } | undefined): BoardSummary {
  const parents = new Set(issues.flatMap((i) => (i.parent ? [i.parent] : [])));
  const mine = (key: string) => keyPrefix(key) === project.key_prefix;
  const releaseIDs = new Set(releaseRuns?.releases.map((r) => r.id));
  const releaseRunIDs = new Set(releaseRuns?.runs.filter((r) => r.ReleaseID && releaseIDs.has(r.ReleaseID)).map((r) => r.ID));
  const waiting = inbox && releaseRuns
    ? inbox.approvals.filter((a) => mine(a.issue_key) || releaseRunIDs.has(a.run_id)).length +
      inbox.questions.filter((q) => mine(q.issue_key)).length +
      inbox.specs.filter((s) => s.project === project.name).length +
      (inbox.plans ?? []).filter((p) => p.project === project.name).length +
      (inbox.triage ?? []).filter((t) => t.project === project.name).length
    : undefined;
  return {
    running: issues.filter((i) => i.status === "running" && !parents.has(i.key)).length,
    waiting,
    merged: issues.filter((i) => i.status === "merged" || i.status === "released" || i.status === "done").length,
    spent: issues.reduce((c, i) => c + i.cost_usd, 0),
  };
}

// graphIssues is what the dependency graph draws: the unfinished issues, and
// finished ones only while an unfinished issue waits for them (or all, when
// finished issues are asked for).
export function graphIssues(issues: IssueSummary[], finished: boolean): IssueSummary[] {
  if (finished) return issues;
  return issues.filter((i) => !isFinished(i.status) || issues.some((o) => o.depends_on.includes(i.key) && !isFinished(o.status)));
}

// matchesQuery says whether an issue matches the board's or the backlog's
// search: its key, title or a label, without regard to case.
export function matchesQuery(i: IssueSummary, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (q === "") return true;
  return i.key.toLowerCase().includes(q) || i.title.toLowerCase().includes(q) || i.labels.some((l) => l.toLowerCase().includes(q));
}

export type LaneID = "ready" | "running" | "queue" | "merged";

// Lane is one column of the board's lanes (D225): its issues and, for the
// first two, what a person does to those selected (run them, stop them).
export type Lane = { id: LaneID; title: string; issues: IssueSummary[]; more: number; action?: "run" | "stop" };

// MERGED_SHOWN is how many of the newest finished issues (merged, released or
// done) the Merged lane shows;
// the list shows the rest.
export const MERGED_SHOWN = 8;

const laneOf = (status: string): LaneID | undefined => {
  switch (status) {
    case "ready":
    case "failed":
      return "ready";
    case "refining":
    case "running":
    case "awaiting_human":
      return "running";
    case "queued":
      return "queue";
    case "merged":
    case "released":
    case "done": // finished without a change (D271): it sits with what finished
      return "merged";
  }
  return undefined; // drafts are the backlog's; canceled issues show nowhere
};

// boardLanes sorts the issues that do the work (leaves, D214) into the
// board's lanes: Ready, Running, In queue and Merged, the newest merged first
// and at most MERGED_SHOWN of them; the others by priority, then number.
// Drafts wait in the backlog. types narrows to issue types when it has any.
export function boardLanes(issues: IssueSummary[], opts: { query?: string; types?: ReadonlySet<string> } = {}): Lane[] {
  const parents = new Set(issues.flatMap((i) => (i.parent ? [i.parent] : [])));
  const lanes: Record<LaneID, IssueSummary[]> = { ready: [], running: [], queue: [], merged: [] };
  for (const i of issues) {
    const lane = laneOf(i.status);
    if (!lane || parents.has(i.key)) continue;
    if (opts.types?.size && !opts.types.has(i.type)) continue;
    if (!matchesQuery(i, opts.query ?? "")) continue;
    lanes[lane].push(i);
  }
  const byPriority = (a: IssueSummary, b: IssueSummary) => b.priority - a.priority || a.number - b.number;
  const merged = [...lanes.merged].sort((a, b) => b.number - a.number);
  return [
    { id: "ready", title: "Ready", issues: [...lanes.ready].sort(byPriority), more: 0, action: "run" },
    { id: "running", title: "Running", issues: [...lanes.running].sort(byPriority), more: 0, action: "stop" },
    { id: "queue", title: "In queue", issues: [...lanes.queue].sort(byPriority), more: 0 },
    { id: "merged", title: "Merged", issues: merged.slice(0, MERGED_SHOWN), more: Math.max(0, merged.length - MERGED_SHOWN) },
  ];
}

// laneSelectable says whether a card offers its lane's action: Run for a
// ready issue, or a failed one (a retry), Stop for one running or waiting for
// a person (D226).
export function laneSelectable(lane: Lane, i: IssueSummary): boolean {
  if (lane.action === "run") return i.status === "ready" || i.status === "failed";
  if (lane.action === "stop") return canStop(i.status);
  return false;
}

// laneWhyNot says why a card of a lane with an action has none: the checkbox
// shows disabled with this as its title. Undefined when the card is selectable
// or its lane has no action.
export function laneWhyNot(lane: Lane, i: IssueSummary): string | undefined {
  if (!lane.action || laneSelectable(lane, i)) return undefined;
  if (lane.action === "stop") return `${i.key} is ${i.status}; only a running issue is stopped. Its spec is being written.`;
  return `${i.key} is ${i.status}; it cannot be started from here.`;
}

// CardActivity is what a running card shows: the step the run is at and how
// many of the plan's steps are done.
export type CardActivity = { current?: string; done: number; total: number };

// cardActivity reads a run's progress from its snapshotted plan and its steps:
// the step going now (the newest one not finished) and the plan's steps that
// succeeded or were skipped.
export function cardActivity(plan: readonly { step_id: string }[], steps: readonly Step[]): CardActivity {
  const ids = new Set(plan.map((p) => p.step_id));
  const done = new Set(steps.filter((s) => s.status === "succeeded" || s.status === "skipped").map((s) => s.step_id));
  const live = [...steps].reverse().find((s) => s.status === "running" || s.status === "awaiting_human" || s.status === "pending");
  return { current: live?.step_id, done: [...done].filter((id) => ids.has(id)).length, total: ids.size };
}

// queueBatch words an entry's place among those tested together ("batch 2 of
// 3"); undefined outside a batch.
export function queueBatch(e: { batch_position?: number; batch_size?: number } | undefined): string | undefined {
  return e?.batch_position && e.batch_size && e.batch_size > 1 ? `batch ${e.batch_position} of ${e.batch_size}` : undefined;
}

// releaseVersion is the version of the release an issue shipped in.
export function releaseVersion(key: string, releases: readonly ReleaseSummary[] | undefined): string | undefined {
  return releases?.find((r) => r.version && r.issues.includes(key))?.version;
}

// listSelectable says whether a row of the list offers a checkbox: a leaf that
// can be started (a draft, a ready or a failed issue: a retry) or stopped. A
// parent, an issue on the merge queue, one refining and a finished one have none.
export function listSelectable(i: IssueSummary, parents: ReadonlySet<string>): boolean {
  if (parents.has(i.key)) return false;
  return canStop(i.status) || i.status === "draft" || i.status === "ready" || i.status === "failed";
}
