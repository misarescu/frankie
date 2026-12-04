import { expect, test } from "bun:test";
import type { IssueDetail, Project } from "./issues";
import {
  blockerOptions, canBlock, canOrder, checkPlan, checkSplit, decidePlan, descendants, dropEdge, editPlan, MAX_ITEM_TITLE, newSplitItem, planBlocker, planCounts,
  planIdea, planTree, planWaits, removeItem, removeSplitItem, repositoriesLeft, samePlan, setEdge, splitBlocker, splitEdge, startPlan, startSplit, toggleBlocker,
  updateItem, type PlanEdge, type PlanItem,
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
  expect(planCounts([item("a", { type: "issue" }), item("b", { type: "issue" })])).toBe("0 stories, 0 tasks, 2 issues");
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
  // D214: the type is a label; any issue but a bug is planned.
  for (const type of ["story", "task", "issue"]) expect(planBlocker(epic({ type }), github)).toBeNull();
  expect(planBlocker(epic({ type: "bug" }), github)).toBe("a bug is not planned");
  expect(planBlocker(epic({ status: "merged" }), github)).toBe("the issue is merged");
  expect(planBlocker(epic({ status: "failed" }), github)).toBe("the issue is failed");
  expect(planBlocker(epic({ status: "running" }), github)).toBe("the issue is running");
  expect(planBlocker(epic(), undefined)).toContain("no repository");
  expect(planBlocker(epic(), { provider: "gitlab", repository: "a/b" })).toContain("cannot keep a parent or blockers");
  expect(planBlocker(epic({ source_ref: undefined }), github)).toContain("not on its tracker");
  expect(planBlocker(epic({ planning: true }), github)).toBe("the planner is working on it");
  expect(planBlocker(epic({ plan: { kind: "breakdown", state: "proposed", items: [], edges: [], written: [] } }), github)).toBe("a plan waits for a decision");
  expect(planBlocker(epic({ plan: { kind: "breakdown", state: "rejected", items: [], edges: [], written: [] } }), github)).toBeNull(); // plan again with the feedback
});

// D198: a story is split when the project links several repositories and nothing else is going on.
const story = (o: Partial<IssueDetail> = {}) => ({ type: "story", status: "draft", source_ref: "https://github.com/a/b/issues/1", children: [], ...o });
const twoRepos: Pick<Project, "provider" | "repository" | "repositories"> = {
  provider: "github", repository: "a/b",
  repositories: [{ id: "1", full_name: "a/b", base_branch: "main", provider: "github", primary: true, position: 0 }, { id: "2", full_name: "a/c", base_branch: "main", provider: "github", primary: false, position: 1 }],
};
test("a story is split across repositories when the project has several", () => {
  expect(splitBlocker(story(), twoRepos)).toBeNull();
  // D214: any leaf but a bug is split, whatever its type label.
  for (const type of ["epic", "task", "issue"]) expect(splitBlocker(story({ type }), twoRepos)).toBeNull();
  expect(splitBlocker(story({ type: "bug" }), twoRepos)).toBe("a bug is not split across repositories");
  expect(splitBlocker(story({ status: "merged" }), twoRepos)).toBe("the issue is merged");
  expect(splitBlocker(story(), undefined)).toContain("no repository");
  expect(splitBlocker(story(), { ...twoRepos, repositories: twoRepos.repositories.slice(0, 1) })).toContain("one repository");
  expect(splitBlocker(story(), { ...twoRepos, provider: "gitlab" })).toContain("cannot keep a parent or blockers");
  expect(splitBlocker(story({ source_ref: undefined }), twoRepos)).toContain("not on its tracker");
  const child = { key: "gc-2", type: "task", title: "t", status: "draft" };
  expect(splitBlocker(story({ children: [child] }), twoRepos)).toBe("the issue already has issues under it");
  expect(splitBlocker(story({ children: [{ ...child, status: "canceled" }] }), twoRepos)).toBeNull();
  expect(splitBlocker(story({ planning: true }), twoRepos)).toBe("the planner is working on it");
  expect(splitBlocker(story({ plan: { kind: "split", state: "proposed", items: [], edges: [], written: [] } }), twoRepos)).toBe("a plan waits for a decision");
  expect(splitBlocker(story({ plan: { kind: "split", state: "rejected", items: [], edges: [], written: [] } }), twoRepos)).toBeNull();
});

const sub = (id: string, repository: string, o: Partial<PlanItem> = {}): PlanItem => ({ id, type: "task", title: `Part ${id}`, body: "", repository, contract: "", ...o });
const parts: PlanItem[] = [sub("p", "a/proto"), sub("a", "a/api"), sub("g", "a/gateway")];
const repos = ["a/api", "a/proto", "a/gateway", "a/lib"];
const edges: PlanEdge[] = [{ from: "p", to: "a", mode: "released" }, { from: "a", to: "g", mode: "together" }];

test("an edited split is checked as the control plane checks it", () => {
  expect(checkSplit(parts, edges, repos)).toBeNull();
  expect(checkSplit(parts.slice(0, 1), [], repos)).toContain("at least two");
  expect(checkSplit([parts[0]!, sub("a", "")], [], repos)).toContain("Choose the repository");
  expect(checkSplit([parts[0]!, sub("a", "a/other")], [], repos)).toContain("not a repository of this project");
  expect(checkSplit([parts[0]!, sub("a", "A/PROTO")], [], repos)).toContain("has two sub-issues");
  expect(checkSplit([parts[0]!, sub("a", "a/api", { title: " " })], [], repos)).toBe("Every issue needs a title.");
  expect(checkSplit(parts, [...edges, { from: "g", to: "p", mode: "together" }], repos)).toContain("in a circle");
});

test("the order of a split is edited an edge at a time, without a circle", () => {
  expect(canOrder(parts, edges, "p", "g")).toBe(true);
  expect(canOrder(parts, edges, "g", "p")).toBe(false); // p -> a -> g would become a circle
  expect(canOrder(parts, edges, "a", "p")).toBe(false); // the other way round exists
  expect(canOrder(parts, edges, "p", "a")).toBe(false); // already there
  expect(canOrder(parts, edges, "p", "p")).toBe(false);
  expect(setEdge(edges, "p", "g", "together")).toHaveLength(3);
  expect(setEdge(edges, "p", "a", "together").find((e) => e.to === "a")!.mode).toBe("together");
  expect(edges.find((e) => e.to === "a")!.mode).toBe("released"); // the input is not changed
  expect(dropEdge(edges, "p", "a")).toEqual([{ from: "a", to: "g", mode: "together" }]);
  expect(splitEdge(edges, "a", "g")?.mode).toBe("together");
  // Removing a sub-issue takes its edges.
  const gone = removeSplitItem(parts, edges, "a");
  expect(gone.items.map((i) => i.id)).toEqual(["p", "g"]);
  expect(gone.edges).toEqual([]);
});

test("a repository is offered once and a new sub-issue gets a free name", () => {
  expect(repositoriesLeft(parts, repos)).toEqual(["a/lib"]);
  expect(repositoriesLeft(parts, ["A/API"])).toEqual([]); // case does not matter
  const fresh = newSplitItem([...parts, sub("p4", "a/lib")], "a/lib");
  expect(fresh).toMatchObject({ type: "task", title: "", repository: "a/lib" });
  expect(["p", "a", "g", "p4"]).not.toContain(fresh.id);
  expect(planCounts(parts, edges, "split")).toBe("3 sub-issues, 2 dependencies");
  expect(planCounts(parts.slice(0, 1), [], "split")).toBe("1 sub-issue");
  expect(samePlan(parts, parts, edges, edges)).toBe(true);
  expect(samePlan(parts, parts, edges, setEdge(edges, "p", "a", "together"))).toBe(false);
  expect(samePlan(parts, updateItem(parts, "p", { contract: "x" }), edges, edges)).toBe(false);
  expect(samePlan(parts, updateItem(parts, "p", { repository: "a/lib" }), edges, edges)).toBe(false);
});

const reply = (status: number, body: unknown = {}) => async () => new Response(typeof body === "string" ? body : JSON.stringify(body), { status });

test("the writes go to the plan routes and say why they were refused", async () => {
  const calls: { url: string; init?: RequestInit }[] = [];
  const ok = (status: number, body: unknown) => async (url: string, init?: RequestInit) => { calls.push({ url, init }); return reply(status, body)(); };

  await startPlan(ok(202, {}), "gc-1");
  expect(calls[0]!.url).toBe("/api/issues/gc-1/plan");
  expect(calls[0]!.init?.method).toBe("POST");
  await expect(startPlan(reply(409, "a plan already waits for a decision"), "gc-1")).rejects.toThrow("a plan already waits");

  const saved = await editPlan(ok(200, { kind: "breakdown", state: "proposed", items, edges: [], written: [] }), "gc-1", items);
  expect(calls[1]!.url).toBe("/api/issues/gc-1/plan");
  expect(calls[1]!.init?.method).toBe("PUT");
  expect(JSON.parse(String(calls[1]!.init?.body)).items).toHaveLength(4);
  expect(saved.state).toBe("proposed");
  await expect(editPlan(reply(200), "gc-1", [])).rejects.toThrow("at least one"); // refused before it is sent

  // A split is asked for on its own route, and saved with its edges (D198).
  await startSplit(ok(202, {}), "gc-1");
  expect(calls[calls.length - 1]!.url).toBe("/api/issues/gc-1/split");
  await expect(startSplit(reply(422, "the project links one repository"), "gc-1")).rejects.toThrow("one repository");
  await editPlan(ok(200, { kind: "split", state: "proposed", items: parts, edges, written: [] }), "gc-1", parts, edges);
  const sent = JSON.parse(String(calls[calls.length - 1]!.init?.body));
  expect(sent.items).toHaveLength(3);
  expect(sent.edges).toEqual(edges);
  calls.length = 2; // the two calls of the split are not counted below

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
