import { expect, test } from "bun:test";
import type { IssueDetail, Project } from "./issues";
import {
  blockerOptions, canBlock, checkPlan, decidePlan, descendants, editPlan, MAX_ITEM_TITLE, planBlocker, planCounts, planIdea, planTree, planWaits,
  removeItem, samePlan, startPlan, toggleBlocker, updateItem, type PlanItem,
} from "./plan";

const item = (id: string, o: Partial<PlanItem> = {}): PlanItem => ({ id, type: "task", title: `Item ${id}`, body: "", ...o });

// A story with two tasks, the second waiting for the first, and a loose task
// that waits for the story.
const items: PlanItem[] = [
  item("s1", { type: "story" }),
  item("t1", { parent: "s1" }),
  item("t2", { parent: "s1", blocked_by: ["t1"] }),
  item("t3", { blocked_by: ["s1"] }),
];

test("a plan is a tree of stories with their tasks, in list order", () => {
  const tree = planTree(items);
  expect(tree.map((n) => n.item.id)).toEqual(["s1", "t3"]);
  expect(tree[0]!.children.map((n) => n.item.id)).toEqual(["t1", "t2"]);
  // An item whose parent is not in the list is still shown, as a root.
  expect(planTree([item("a", { parent: "gone" }), item("b", { parent: "b" })]).map((n) => n.item.id)).toEqual(["a", "b"]);
  expect(descendants(items, "s1")).toEqual(["t1", "t2"]);
  expect(descendants(items, "t1")).toEqual([]);
});

test("removing an item takes what is under it and every wait for them", () => {
  const out = removeItem(items, "s1");
  expect(out.map((i) => i.id)).toEqual(["t3"]);
  expect(out[0]!.blocked_by).toBeUndefined();
  const one = removeItem(items, "t1");
  expect(one.map((i) => i.id)).toEqual(["s1", "t2", "t3"]);
  expect(one.find((i) => i.id === "t2")!.blocked_by).toBeUndefined();
  expect(one.find((i) => i.id === "t3")!.blocked_by).toEqual(["s1"]);
  expect(items.find((i) => i.id === "t2")!.blocked_by).toEqual(["t1"]); // the input is not changed
});

// The control plane refuses what makes an issue wait for itself, so the editor
// does not offer it (domain.CheckIssueGraph).
test("an item can wait only for what does not wait for it", () => {
  expect(canBlock(items, "t1", "t2")).toBe(false); // t2 waits for t1
  expect(canBlock(items, "t1", "t1")).toBe(false);
  expect(canBlock(items, "s1", "t1")).toBe(false); // a story is done only once its tasks are
  expect(canBlock(items, "t1", "s1")).toBe(false); // a task cannot wait for its own story
  expect(canBlock(items, "t3", "t2")).toBe(true);
  expect(canBlock(items, "t1", "t3")).toBe(false); // t3 waits for s1, which waits for t1
  expect(blockerOptions(items, "t3").map((i) => i.id)).toEqual(["s1", "t1", "t2"]); // s1 stays: it is chosen already
  expect(blockerOptions(items, "t1").map((i) => i.id)).toEqual([]);
});

test("choosing a blocker adds it once and unchoosing drops it", () => {
  let next = toggleBlocker(items, "t3", "t2", true);
  next = toggleBlocker(next, "t3", "t2", true);
  expect(next.find((i) => i.id === "t3")!.blocked_by).toEqual(["s1", "t2"]);
  next = toggleBlocker(toggleBlocker(next, "t3", "s1", false), "t3", "t2", false);
  expect(next.find((i) => i.id === "t3")!.blocked_by).toBeUndefined();
  expect(updateItem(items, "t1", { title: "New" }).find((i) => i.id === "t1")!.title).toBe("New");
});

test("an edited plan is checked before it is saved", () => {
  expect(checkPlan(items)).toBeNull();
  expect(checkPlan([])).toContain("at least one");
  expect(checkPlan([item("a", { title: "  " })])).toBe("Every issue needs a title.");
  expect(checkPlan([item("a", { title: "x".repeat(MAX_ITEM_TITLE + 1) })])).toContain("longer than");
  expect(checkPlan([item("a", { flag: "New UI" })])).toContain("not a flag key");
  expect(checkPlan([item("a", { flag: "new-ui" })])).toBeNull();
  expect(checkPlan(Array.from({ length: 61 }, (_, n) => item(`i${n}`)))).toContain("at most 60");
});

test("a plan counts what it holds and tells an unchanged copy", () => {
  expect(planCounts(items)).toBe("1 story, 3 tasks, 2 blockers");
  expect(planCounts([item("a", { type: "bug" })])).toBe("0 stories, 0 tasks, 1 bug");
  expect(samePlan(items, items.map((i) => ({ ...i })))).toBe(true);
  expect(samePlan(items, updateItem(items, "t1", { title: "Item t1 " }))).toBe(true); // a trailing space is not an edit
  expect(samePlan(items, updateItem(items, "t1", { body: "x" }))).toBe(false);
  expect(samePlan(items, toggleBlocker(items, "t3", "t1", true))).toBe(false);
  expect(planWaits({ state: "proposed" })).toBe(true);
  expect(planWaits({ state: "approving" })).toBe(true);
  expect(planWaits({ state: "rejected" })).toBe(false);
  expect(planWaits(undefined)).toBe(false);
});

const epic = (o: Partial<IssueDetail> = {}) => ({ type: "epic", status: "draft", source_ref: "https://github.com/a/b/issues/1", ...o });
const github: Pick<Project, "provider" | "repository"> = { provider: "github", repository: "a/b" };

// D174, D178: a plan needs an epic on a host that keeps parents and blockers.
test("an epic is planned when nothing else is going on", () => {
  expect(planBlocker(epic(), github)).toBeNull();
  expect(planBlocker(epic(), { repository: "a/b" })).toBeNull(); // an older control plane sends no provider
  expect(planBlocker(epic({ type: "story" }), github)).toBe("only an epic is planned");
  expect(planBlocker(epic({ status: "merged" }), github)).toBe("the epic is merged");
  expect(planBlocker(epic({ status: "failed" }), github)).toBe("the epic is failed");
  expect(planBlocker(epic(), undefined)).toContain("no repository");
  expect(planBlocker(epic(), { provider: "gitlab", repository: "a/b" })).toContain("cannot keep a parent or blockers");
  expect(planBlocker(epic({ source_ref: undefined }), github)).toContain("no issue on the git host");
  expect(planBlocker(epic({ planning: true }), github)).toBe("the planner is working on it");
  expect(planBlocker(epic({ plan: { state: "proposed", items: [], written: [] } }), github)).toBe("a plan waits for a decision");
  expect(planBlocker(epic({ plan: { state: "rejected", items: [], written: [] } }), github)).toBeNull(); // plan again with the feedback
});

const reply = (status: number, body: unknown = {}) => async () => new Response(typeof body === "string" ? body : JSON.stringify(body), { status });

test("the writes go to the plan routes and say why they were refused", async () => {
  const calls: { url: string; init?: RequestInit }[] = [];
  const ok = (status: number, body: unknown) => async (url: string, init?: RequestInit) => { calls.push({ url, init }); return reply(status, body)(); };

  await startPlan(ok(202, {}), "gc-1");
  expect(calls[0]!.url).toBe("/api/issues/gc-1/plan");
  expect(calls[0]!.init?.method).toBe("POST");
  await expect(startPlan(reply(409, "a plan already waits for a decision"), "gc-1")).rejects.toThrow("a plan already waits");

  const saved = await editPlan(ok(200, { state: "proposed", items, written: [] }), "gc-1", items);
  expect(calls[1]!.url).toBe("/api/issues/gc-1/plan");
  expect(calls[1]!.init?.method).toBe("PUT");
  expect(JSON.parse(String(calls[1]!.init?.body)).items).toHaveLength(4);
  expect(saved.state).toBe("proposed");
  await expect(editPlan(reply(200), "gc-1", [])).rejects.toThrow("at least one"); // refused before it is sent

  const decided = await decidePlan(ok(200, { written: [{ id: "s1", key: "gc-2" }] }), "gc-1", "approve", " ");
  expect(calls[2]!.url).toBe("/api/issues/gc-1/plan/decision");
  expect(JSON.parse(String(calls[2]!.init?.body))).toEqual({ decision: "approve", feedback: "" });
  expect(decided.written?.[0]?.key).toBe("gc-2");
  await expect(decidePlan(reply(200), "gc-1", "reject", "  ")).rejects.toThrow("say what to change");
  await expect(decidePlan(reply(502, "could not write every issue"), "gc-1", "approve", "")).rejects.toThrow("could not write");

  const epicReply = await planIdea(ok(201, { key: "gc-9", warning: "" }), "gc", "  Readers can search  ");
  expect(calls[3]!.url).toBe("/api/projects/gc/ideas");
  expect(JSON.parse(String(calls[3]!.init?.body))).toEqual({ idea: "Readers can search" });
  expect(epicReply.key).toBe("gc-9");
  await expect(planIdea(reply(201), "gc", "  ")).rejects.toThrow("Describe the idea");
  await expect(planIdea(reply(422, "cannot keep a parent"), "gc", "x")).rejects.toThrow("cannot keep a parent");
});
