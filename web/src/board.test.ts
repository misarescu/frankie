import { expect, test } from "bun:test";
import type { Approval } from "./approvals";
import { boardLanes, boardRows, boardSummary, cardActivity, graphIssues, laneSelectable, laneWhyNot, listSelectable, queueBatch, releaseVersion, MERGED_SHOWN, waitsFor, type Inbox, type Lane } from "./board";
import type { RunSummary } from "./events";
import type { IssueSummary, Project } from "./issues";
import type { Question } from "./questions";
import type { ReleaseSummary } from "./releases";
import type { PlanInbox } from "./plan";
import type { TriageInbox } from "./triage";
import type { Spec } from "./specs";

const issue = (key: string, over: Partial<IssueSummary> = {}): IssueSummary => ({
  key, number: Number(key.split("-")[1]), type: "task", title: key, status: "ready", priority: 0,
  depends_on: [], labels: [], cost_usd: 0, total_cost_usd: 0, ...over,
});

const project: Project = { id: "p", name: "acme/shop", key_prefix: "gc", repositories: [] };

const issues = [
  issue("gc-1", { type: "epic" }),
  issue("gc-2", { parent: "gc-1", type: "story" }),
  issue("gc-3", { parent: "gc-2", status: "running", cost_usd: 1.5 }),
  issue("gc-4", { parent: "gc-2", status: "merged", cost_usd: 0.5 }),
  issue("gc-5", { status: "merged", cost_usd: 0.25 }),
  issue("gc-6", { depends_on: ["gc-3", "gc-4", "oth-9"] }),
];

const shape = (rows: ReturnType<typeof boardRows>) => rows.map((r) => `${"  ".repeat(r.depth)}${r.issue.key}/${r.children}`);

test("boardRows hides finished issues unless asked for, and counts the sub-issues each row shows", () => {
  expect(shape(boardRows(issues, { finished: false }))).toEqual(["gc-1/1", "  gc-2/1", "    gc-3/0", "gc-6/0"]);
  expect(shape(boardRows(issues, { finished: true }))).toEqual(["gc-1/1", "  gc-2/2", "    gc-3/0", "    gc-4/0", "gc-5/0", "gc-6/0"]);
});

test("boardRows folds a collapsed issue's subtree but keeps the issue and what follows it", () => {
  expect(shape(boardRows(issues, { finished: true, collapsed: new Set(["gc-2"]) }))).toEqual(["gc-1/1", "  gc-2/2", "gc-5/0", "gc-6/0"]);
  expect(shape(boardRows(issues, { finished: true, collapsed: new Set(["gc-1", "gc-2"]) }))).toEqual(["gc-1/1", "gc-5/0", "gc-6/0"]);
  // collapsing a leaf changes nothing
  expect(shape(boardRows(issues, { finished: false, collapsed: new Set(["gc-6"]) }))).toEqual(["gc-1/1", "  gc-2/1", "    gc-3/0", "gc-6/0"]);
});

const inbox = (over: Partial<Inbox> = {}): Inbox => ({ approvals: [], questions: [], specs: [], ...over });
const byKey = new Map(issues.map((i) => [i.key, i]));

test("waitsFor lists the dependencies not finished yet, and keeps ones from elsewhere", () => {
  expect(waitsFor(issues[5]!, byKey, inbox())).toEqual([{ kind: "issue", key: "gc-3" }, { kind: "issue", key: "oth-9" }]);
});

test("waitsFor names a person for what waits in the inbox, linked to its kind", () => {
  const i = issue("gc-7", { status: "running" });
  const got = waitsFor(i, byKey, inbox({
    approvals: [{ issue_key: "gc-7" } as Approval],
    questions: [{ issue_key: "gc-7" } as Question],
    specs: [{ key: "gc-8" } as Spec],
  }));
  expect(got).toEqual([
    { kind: "person", text: "a gate decision", href: "/approvals?kind=gate" },
    { kind: "person", text: "an answer", href: "/approvals?kind=question" },
  ]);
  expect(waitsFor(issue("gc-8", { status: "refining" }), byKey, inbox({ specs: [{ key: "gc-8" } as Spec] })))
    .toEqual([{ kind: "person", text: "spec approval", href: "/approvals?kind=spec" }]);
});

// D178: an epic whose plan waits in the inbox waits for a person, and counts for its project.
test("an epic with a plan waiting waits for plan approval, and the project's summary counts it", () => {
  const plans = [{ key: "gc-1", project: "acme/shop" } as PlanInbox, { key: "oth-1", project: "acme/other" } as PlanInbox];
  expect(waitsFor(issue("gc-1", { type: "epic" }), byKey, inbox({ plans })))
    .toEqual([{ kind: "person", text: "plan approval", href: "/approvals?kind=plan" }]);
  expect(waitsFor(issue("gc-1", { type: "epic" }), byKey, inbox())).toEqual([]);
  expect(boardSummary(project, [], inbox({ plans }), { runs: [], releases: [] }).waiting).toBe(1);
});

// D270: an issue whose triage pick waits for confirmation waits for a person, and counts for its project.
test("an issue with a triage pick waiting waits for a workflow choice, and the project's summary counts it", () => {
  const triage = [{ key: "gc-4", project: "acme/shop" } as TriageInbox, { key: "oth-4", project: "acme/other" } as TriageInbox];
  expect(waitsFor(issue("gc-4", { status: "ready" }), byKey, inbox({ triage })))
    .toEqual([{ kind: "person", text: "a workflow choice", href: "/approvals?kind=triage" }]);
  expect(waitsFor(issue("gc-4", { status: "ready" }), byKey, inbox())).toEqual([]);
  expect(boardSummary(project, [], inbox({ triage }), { runs: [], releases: [] }).waiting).toBe(1);
});

test("waitsFor points an issue left to a person at its open change request", () => {
  const cr = { number: 12, url: "https://example.test/pull/12", status: "open" };
  expect(waitsFor(issue("gc-9", { status: "awaiting_human", change_request: cr }), byKey, inbox()))
    .toEqual([{ kind: "person", text: "review of #12", href: cr.url, external: true }]);
  expect(waitsFor(issue("gc-9", { status: "awaiting_human", change_request: { ...cr, status: "merged" } }), byKey, inbox())).toEqual([]);
});

test("waitsFor says nothing for a finished issue", () => {
  expect(waitsFor(issue("gc-10", { status: "canceled", depends_on: ["gc-3"] }), byKey, inbox())).toEqual([]);
});

test("boardSummary counts running leaves, the project's waiting items, merged issues and all spend", () => {
  const run = (id: string, over: Partial<RunSummary> = {}): RunSummary => ({ ID: id, Status: "running", IssueKey: "", IssueTitle: "", CreatedAt: "", CostUSD: 0, ...over });
  const s = boardSummary(project, [...issues, issue("gc-7", { type: "story", status: "running" }), issue("gc-8", { parent: "gc-7", status: "running" })], inbox({
    approvals: [{ issue_key: "gc-6", run_id: "r1" } as Approval, { issue_key: "release-abc", run_id: "r2" } as Approval,
      { issue_key: "release-def", run_id: "r3" } as Approval, { issue_key: "oth-1", run_id: "r4" } as Approval],
    questions: [{ issue_key: "gc-3" } as Question, { issue_key: "oth-2" } as Question],
    specs: [{ key: "gc-2", project: "acme/shop" } as Spec, { key: "oth-3", project: "acme/other" } as Spec],
  }), {
    runs: [run("r2", { ReleaseID: "rel-1" }), run("r3", { ReleaseID: "rel-other" })],
    releases: [{ id: "rel-1" } as ReleaseSummary],
  });
  // running: gc-3 and gc-8, not the story gc-7 above gc-8
  expect(s).toEqual({ running: 2, waiting: 4, merged: 2, spent: 2.25 });
});

test("boardSummary leaves the waiting count unknown until the inbox, runs and releases have all answered", () => {
  const releaseRuns = { runs: [], releases: [] };
  expect(boardSummary(project, issues, undefined, undefined).waiting).toBeUndefined();
  expect(boardSummary(project, issues, inbox(), undefined).waiting).toBeUndefined();
  expect(boardSummary(project, issues, undefined, releaseRuns).waiting).toBeUndefined();
  expect(boardSummary(project, issues, inbox(), releaseRuns).waiting).toBe(0);
});

test("graphIssues keeps a finished issue only while an unfinished one waits for it", () => {
  const keys = (is: IssueSummary[]) => is.map((i) => i.key);
  expect(keys(graphIssues(issues, false))).toEqual(["gc-1", "gc-2", "gc-3", "gc-4", "gc-6"]);
  expect(keys(graphIssues(issues, true))).toHaveLength(6);
});

const laneKeys = (lanes: ReturnType<typeof boardLanes>) => Object.fromEntries(lanes.map((l) => [l.id, l.issues.map((i) => i.key)]));

test("boardLanes sorts the leaves into Ready, Running, In queue and Merged; drafts, parents and canceled issues show nowhere (D225)", () => {
  const all = [
    issue("gc-1", { type: "epic" }),
    issue("gc-2", { parent: "gc-1", type: "story" }),
    issue("gc-3", { parent: "gc-2", status: "running" }),
    issue("gc-4", { parent: "gc-2", status: "awaiting_human" }),
    issue("gc-5", { status: "ready", priority: 1 }),
    issue("gc-6", { status: "failed" }),
    issue("gc-7", { status: "queued" }),
    issue("gc-8", { status: "merged" }),
    issue("gc-9", { status: "released" }),
    issue("gc-10", { status: "draft" }),
    issue("gc-11", { status: "canceled" }),
    issue("gc-12", { status: "ready" }),
  ];
  const lanes = boardLanes(all);
  expect(laneKeys(lanes)).toEqual({ ready: ["gc-5", "gc-6", "gc-12"], running: ["gc-3", "gc-4"], queue: ["gc-7"], merged: ["gc-9", "gc-8"] });
  expect(lanes.map((l) => l.action)).toEqual(["run", "stop", undefined, undefined]);
  const [ready, running] = lanes as [Lane, Lane];
  expect(ready.issues.filter((i) => laneSelectable(ready, i)).map((i) => i.key)).toEqual(["gc-5", "gc-6", "gc-12"]);
  expect(running.issues.filter((i) => laneSelectable(running, i)).map((i) => i.key)).toEqual(["gc-3", "gc-4"]);
});

test("boardLanes searches keys, titles and labels, narrows to types and shows the newest merged only", () => {
  const all = [
    issue("gc-1", { title: "Export shelves", status: "ready" }),
    issue("gc-2", { labels: ["Shelves"], status: "running", type: "bug" }),
    issue("gc-3", { status: "ready" }),
    ...Array.from({ length: MERGED_SHOWN + 2 }, (_, n) => issue(`gc-${10 + n}`, { status: "merged" })),
  ];
  expect(laneKeys(boardLanes(all, { query: "shelves" }))).toEqual({ ready: ["gc-1"], running: ["gc-2"], queue: [], merged: [] });
  expect(laneKeys(boardLanes(all, { query: "GC-3" })).ready).toEqual(["gc-3"]);
  expect(laneKeys(boardLanes(all, { types: new Set(["bug"]) }))).toEqual({ ready: [], running: ["gc-2"], queue: [], merged: [] });
  const merged = boardLanes(all)[3]!;
  expect(merged.issues.length).toBe(MERGED_SHOWN);
  expect(merged.issues[0]!.key).toBe(`gc-${10 + MERGED_SHOWN + 1}`);
  expect(merged.more).toBe(2);
});

test("a refining card has a disabled checkbox with a reason; a failed one is selectable to retry (D226)", () => {
  const lanes = boardLanes([issue("gc-1", { status: "refining" }), issue("gc-2", { status: "failed" })]);
  const [ready, running] = lanes as [Lane, Lane];
  const refining = running.issues[0]!;
  expect(laneSelectable(running, refining)).toBe(false);
  expect(laneWhyNot(running, refining)).toContain("only a running issue is stopped");
  expect(laneSelectable(ready, ready.issues[0]!)).toBe(true);
  expect(laneWhyNot(ready, ready.issues[0]!)).toBeUndefined();
  expect(laneWhyNot(lanes[2] as Lane, refining)).toBeUndefined();
});

test("cardActivity reads the current step and the steps done of the plan", () => {
  const st = (step_id: string, status: string) => ({ id: step_id + status, step_id, attempt: 1, kind: "agent", status, cost_usd: 0, input_tokens: 0, output_tokens: 0 });
  const plan = ["code", "gates", "review", "merge", "release"].map((step_id) => ({ step_id }));
  const a = cardActivity(plan, [st("code", "failed"), st("code", "succeeded"), st("gates", "succeeded"), st("review", "running")]);
  expect(a).toEqual({ current: "review", done: 2, total: 5 });
  expect(cardActivity([], [])).toEqual({ current: undefined, done: 0, total: 0 });
});

test("queueBatch and releaseVersion word a card's badge", () => {
  expect(queueBatch({ batch_position: 2, batch_size: 3 })).toBe("batch 2 of 3");
  expect(queueBatch({ batch_position: 1, batch_size: 1 })).toBeUndefined();
  expect(queueBatch(undefined)).toBeUndefined();
  const rel = { id: "r", version: "v0.6.0", issues: ["gc-9"] } as never;
  expect(releaseVersion("gc-9", [rel])).toBe("v0.6.0");
  expect(releaseVersion("gc-8", [rel])).toBeUndefined();
});

test("the list offers a checkbox on leaves that can be started or stopped only", () => {
  const parents = new Set(["gc-1"]);
  const ok = (key: string, status: string) => listSelectable(issue(key, { status }), parents);
  expect(["ready", "draft", "failed", "running", "awaiting_human"].map((s) => ok("gc-2", s))).toEqual([true, true, true, true, true]);
  expect(["queued", "merged", "released", "canceled", "refining"].map((s) => ok("gc-2", s))).toEqual([false, false, false, false, false]);
  expect(ok("gc-1", "ready")).toBe(false);
});

// M21 (D271): an issue done without a change finishes on the board's last lane,
// and counts with the merged in the summary and in a parent's progress.
test("a done issue sits in the Merged lane and counts as merged", () => {
  const all = [issue("gc-1", { status: "merged" }), issue("gc-2", { status: "done" }), issue("gc-3", { status: "ready" })];
  expect(laneKeys(boardLanes(all))).toEqual({ ready: ["gc-3"], running: [], queue: [], merged: ["gc-2", "gc-1"] });
  expect(boardSummary(project, all, undefined, undefined).merged).toBe(2);
});
