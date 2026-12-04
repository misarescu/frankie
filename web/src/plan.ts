// The planner's breakdown of an issue (M15, D178, D214): the proposal that waits in
// the approvals inbox, the edits a person makes to it before deciding, and the
// writes that start, save and decide it (internal/api/plan.go).

import { isFinished, type IssueDetail, type Project } from "@/issues";
import { canWriteIssues, relationsSupported, type NewIssueReply } from "@/issue-write";

export type PlanItemType = "issue" | "story" | "task" | "bug";

// PlanItem is one issue of a breakdown. id is the planner's own temporary name;
// parent and blocked_by name other items, and no parent puts the item directly
// under the epic.
export type PlanItem = {
  id: string;
  type: PlanItemType;
  title: string;
  body: string;
  parent?: string;
  blocked_by?: string[];
  flag?: string;
  // Only on a split's sub-issues (D198): the project repository the change is
  // made in, and the contract between this part and the others.
  repository?: string;
  contract?: string;
};

// PlanEdge orders two sub-issues of a split: `to` waits for `from`, merging
// together with it or after its release (D191, D198).
export type EdgeMode = "together" | "released";
export type PlanEdge = { from: string; to: string; mode: EdgeMode };

// breakdown is an epic's plan (D178); split is a story divided into one
// sub-issue per repository (D198).
export type PlanKind = "breakdown" | "split";

// proposed waits for a person (and is where an approval that stopped goes
// back to), approving is being written, rejected waits for the planner to run
// again with its feedback.
export type PlanState = "proposed" | "approving" | "rejected";

export type Plan = {
  kind: PlanKind;
  state: PlanState;
  summary?: string;
  items: PlanItem[];
  edges: PlanEdge[]; // a split's dependencies; none for a breakdown
  run_id?: string;
  edited_by?: string;
  feedback?: string;
  write_error?: string; // why the last approval stopped
  written: { id: string; key: string }[]; // items already written to the git host, which cannot change
  approved_by?: string;
};

// PlanInbox is a plan waiting in the approvals inbox, with the epic it plans.
export type PlanInbox = Plan & {
  key: string;
  title: string;
  project: string;
  source_ref?: string;
  labels: string[];
  flags: boolean; // the project ships changes behind feature flags (D159)
  repositories: string[]; // the project's linked repositories, for a split's sub-issues (D198)
  requested_by?: string;
};

export type PlanDecision = "approve" | "reject";

export type PlanDecisionReply = {
  written?: { id: string; key: string }[];
  warnings?: string[];
  restarted?: boolean;
  warning?: string;
};

export const MAX_ITEMS = 60;
export const MAX_ITEM_TITLE = 256;
export const MAX_ITEM_BODY = 20000;

// planWaits says whether a plan waits for a person: proposed or being written.
export const planWaits = (p: Pick<Plan, "state"> | undefined): boolean => p?.state === "proposed" || p?.state === "approving";

// planBlocker says why an issue cannot be planned now, or null when it can: it
// has to be a draft or ready issue that is not a bug, whatever its type label
// (D214), on a git host that keeps a parent and blockers, with no plan waiting
// and no planner running (D178).
export function planBlocker(issue: Pick<IssueDetail, "type" | "status" | "source_ref" | "plan" | "planning">, project: Pick<Project, "provider" | "repository"> | undefined): string | null {
  if (issue.type === "bug") return "a bug is not planned";
  if (issue.status !== "draft" && issue.status !== "ready") return `the issue is ${issue.status.replace("_", " ")}`;
  if (!project || !canWriteIssues(project)) return "the project has no repository to write the issues to";
  if (!relationsSupported(project)) return "this git host cannot keep a parent or blockers on an issue, which a plan is made of";
  if (!issue.source_ref) return "the issue is not on its tracker, so there is nothing to hang the plan under";
  if (issue.planning) return "the planner is working on it";
  if (planWaits(issue.plan)) return "a plan waits for a decision";
  return null;
}

// splitBlocker says why an issue cannot be split across repositories now, or
// null when it can: a draft or ready issue that is not a bug, with no issues under it, on a git host
// that keeps relations, in a project that links several repositories, with no
// plan waiting and no planner running (D198).
export function splitBlocker(
  issue: Pick<IssueDetail, "type" | "status" | "source_ref" | "plan" | "planning" | "children">,
  project: Pick<Project, "provider" | "repository" | "repositories"> | undefined,
): string | null {
  if (issue.type === "bug") return "a bug is not split across repositories";
  if (issue.status !== "draft" && issue.status !== "ready") return `the issue is ${issue.status.replace("_", " ")}`;
  if (!project || !canWriteIssues(project)) return "the project has no repository to write the issues to";
  if (!relationsSupported(project)) return "this git host cannot keep a parent or blockers on an issue, which a split is made of";
  if ((project.repositories?.length ?? 0) < 2) return "the project links one repository, so there is nothing to split across";
  if (!issue.source_ref) return "the issue is not on its tracker, so there is nothing to hang the sub-issues under";
  if (issue.children.some((c) => c.status !== "canceled")) return "the issue already has issues under it";
  if (issue.planning) return "the planner is working on it";
  if (planWaits(issue.plan)) return "a plan waits for a decision";
  return null;
}

// PlanNode is an item with the items under it, in the order of the list.
export type PlanNode = { item: PlanItem; children: PlanNode[] };

// planTree nests the items under their parents; an item whose parent is not in
// the list is a root, so a broken list still shows everything.
export function planTree(items: PlanItem[]): PlanNode[] {
  const ids = new Set(items.map((i) => i.id));
  const nodes = new Map(items.map((i) => [i.id, { item: i, children: [] as PlanNode[] }]));
  const roots: PlanNode[] = [];
  for (const i of items) {
    const node = nodes.get(i.id)!;
    const parent = i.parent && ids.has(i.parent) && i.parent !== i.id ? nodes.get(i.parent) : undefined;
    (parent ? parent.children : roots).push(node);
  }
  return roots;
}

// descendants are the ids of everything under an item.
export function descendants(items: PlanItem[], id: string): string[] {
  const out: string[] = [];
  const walk = (parent: string) => {
    for (const i of items) {
      if (i.parent === parent && !out.includes(i.id)) {
        out.push(i.id);
        walk(i.id);
      }
    }
  };
  walk(id);
  return out;
}

// removeItem takes an item out with everything under it, and out of every
// other item's blockers.
export function removeItem(items: PlanItem[], id: string): PlanItem[] {
  const gone = new Set([id, ...descendants(items, id)]);
  return items
    .filter((i) => !gone.has(i.id))
    .map((i) => {
      if (!i.blocked_by?.some((b) => gone.has(b))) return i;
      const blocked_by = i.blocked_by.filter((b) => !gone.has(b));
      return { ...i, blocked_by: blocked_by.length > 0 ? blocked_by : undefined };
    });
}

// updateItem changes one item.
export const updateItem = (items: PlanItem[], id: string, patch: Partial<PlanItem>): PlanItem[] =>
  items.map((i) => (i.id === id ? { ...i, ...patch } : i));

// waitsOn is what each item cannot finish before, as the control plane counts
// it (domain.CheckIssueGraph): its children, its own blockers and the blockers
// of every ancestor.
function waitsOn(items: PlanItem[]): Map<string, Set<string>> {
  const byID = new Map(items.map((i) => [i.id, i]));
  const waits = new Map<string, Set<string>>(items.map((i) => [i.id, new Set<string>()]));
  for (const i of items) {
    if (i.parent && waits.has(i.parent)) waits.get(i.parent)!.add(i.id);
    const seen = new Set<string>();
    for (let cur: PlanItem | undefined = i; cur && !seen.has(cur.id); cur = cur.parent ? byID.get(cur.parent) : undefined) {
      seen.add(cur.id);
      for (const b of cur.blocked_by ?? []) waits.get(i.id)!.add(b);
    }
  }
  return waits;
}

// canBlock says whether item can wait for blocker without anything waiting for
// itself: the plan must stay free of cycles in what waits for what.
export function canBlock(items: PlanItem[], id: string, blocker: string): boolean {
  if (id === blocker) return false;
  const next = items.map((i) => (i.id === id ? { ...i, blocked_by: [...(i.blocked_by ?? []).filter((b) => b !== blocker), blocker] } : i));
  return !hasCycle(waitsOn(next));
}

// hasCycle says whether anything in the graph waits, through others, for itself.
function hasCycle(waits: Map<string, Set<string>>): boolean {
  const state = new Map<string, "on" | "done">();
  const visit = (id: string): boolean => {
    if (state.get(id) === "on") return true;
    if (state.get(id) === "done") return false;
    state.set(id, "on");
    for (const next of waits.get(id) ?? []) if (visit(next)) return true;
    state.set(id, "done");
    return false;
  };
  return [...waits.keys()].some(visit);
}

// blockerOptions are the other items that item may wait for.
export const blockerOptions = (items: PlanItem[], id: string): PlanItem[] =>
  items.filter((i) => i.id !== id && (items.find((x) => x.id === id)?.blocked_by?.includes(i.id) || canBlock(items, id, i.id)));

// toggleBlocker adds or drops a blocker.
export function toggleBlocker(items: PlanItem[], id: string, blocker: string, on: boolean): PlanItem[] {
  const cur = items.find((i) => i.id === id)?.blocked_by ?? [];
  const next = on ? (cur.includes(blocker) ? cur : [...cur, blocker]) : cur.filter((b) => b !== blocker);
  return updateItem(items, id, { blocked_by: next.length > 0 ? next : undefined });
}

// checkPlan says what keeps an edited breakdown from being saved, or null.
export function checkPlan(items: PlanItem[]): string | null {
  if (items.length === 0) return "A plan needs at least one issue; send it back to ask for another, or leave the epic as it is.";
  if (items.length > MAX_ITEMS) return `A plan has at most ${MAX_ITEMS} issues.`;
  for (const i of items) {
    if (i.title.trim() === "") return "Every issue needs a title.";
    if ([...i.title.trim()].length > MAX_ITEM_TITLE) return `The title of "${i.title.slice(0, 30)}..." is longer than ${MAX_ITEM_TITLE} characters.`;
    if (new TextEncoder().encode(i.body).length > MAX_ITEM_BODY) return `The description of "${i.title.slice(0, 30)}" is longer than ${MAX_ITEM_BODY} bytes.`;
    if (i.flag && !/^[a-z][a-z0-9-]{0,62}$/.test(i.flag)) return `"${i.flag}" is not a flag key: lowercase letters, digits and dashes.`;
  }
  return null;
}

// samePlan says whether two item lists, and the edges of a split, are the same proposal.
export const samePlan = (a: PlanItem[], b: PlanItem[], ea: PlanEdge[] = [], eb: PlanEdge[] = []): boolean =>
  JSON.stringify(a.map(normalize)) === JSON.stringify(b.map(normalize)) && JSON.stringify(ea.map(edgeKey)) === JSON.stringify(eb.map(edgeKey));

const normalize = (i: PlanItem) => ({
  id: i.id, type: i.type, title: i.title.trim(), body: i.body, parent: i.parent || null, blocked_by: i.blocked_by ?? [], flag: i.flag || null,
  repository: i.repository || null, contract: i.contract || null,
});

const edgeKey = (e: PlanEdge) => [e.from, e.to, e.mode];

// counts says in a line what a breakdown holds, or what a split does.
export function planCounts(items: PlanItem[], edges: PlanEdge[] = [], kind: PlanKind = "breakdown"): string {
  if (kind === "split") {
    const parts = [`${items.length} sub-${items.length === 1 ? "issue" : "issues"}`];
    if (edges.length > 0) parts.push(`${edges.length} ${edges.length === 1 ? "dependency" : "dependencies"}`);
    return parts.join(", ");
  }
  const n = (t: PlanItemType) => items.filter((i) => i.type === t).length;
  const parts = [`${n("story")} ${n("story") === 1 ? "story" : "stories"}`, `${n("task")} ${n("task") === 1 ? "task" : "tasks"}`];
  if (n("issue") > 0) parts.push(`${n("issue")} ${n("issue") === 1 ? "issue" : "issues"}`);
  if (n("bug") > 0) parts.push(`${n("bug")} ${n("bug") === 1 ? "bug" : "bugs"}`);
  const blocks = items.reduce((c, i) => c + (i.blocked_by?.length ?? 0), 0);
  if (blocks > 0) parts.push(`${blocks} ${blocks === 1 ? "blocker" : "blockers"}`);
  return parts.join(", ");
}

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

const fail = async (r: Response): Promise<never> => {
  throw new Error((await r.text()).trim() || `status ${r.status}`);
};

// startPlan asks the planner to break an epic down; the proposal waits in the inbox.
export async function startPlan(fetchFn: Fetch, key: string): Promise<void> {
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/plan`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
  if (r.status !== 202) await fail(r);
}

// startSplit asks the planner to split a story into one sub-issue per
// repository; the proposal waits in the inbox (D198).
export async function startSplit(fetchFn: Fetch, key: string): Promise<void> {
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/split`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
  if (r.status !== 202) await fail(r);
}

// editPlan saves the person's changes to a proposal: its items, and a split's
// edges. The editor checks them first (checkPlan, checkSplit); the control
// plane checks again.
export async function editPlan(fetchFn: Fetch, key: string, items: PlanItem[], edges: PlanEdge[] = []): Promise<Plan> {
  if (edges.length === 0 && items.every((i) => i.repository === undefined)) {
    const err = checkPlan(items);
    if (err) throw new Error(err);
  }
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/plan`, {
    method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ items, edges }),
  });
  if (r.status !== 200) await fail(r);
  return r.json() as Promise<Plan>;
}

// decidePlan approves a plan (its issues are written to the git host as drafts)
// or sends it back with what to change (the planner runs again with it).
export async function decidePlan(fetchFn: Fetch, key: string, decision: PlanDecision, feedback: string): Promise<PlanDecisionReply> {
  const f = feedback.trim();
  if (decision === "reject" && f === "") throw new Error("say what to change before sending the plan back");
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/plan/decision`, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ decision, feedback: f }),
  });
  if (r.status !== 200) await fail(r);
  return r.json() as Promise<PlanDecisionReply>;
}

export const MAX_IDEA_BYTES = 20000;

// planIdea writes a rough idea as an epic to the git host and starts planning it.
export async function planIdea(fetchFn: Fetch, prefix: string, idea: string): Promise<NewIssueReply> {
  const text = idea.trim();
  if (text === "") throw new Error("Describe the idea.");
  if (new TextEncoder().encode(text).length > MAX_IDEA_BYTES) throw new Error(`The idea is longer than ${MAX_IDEA_BYTES} bytes.`);
  const r = await fetchFn(`/api/projects/${encodeURIComponent(prefix)}/ideas`, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ idea: text }),
  });
  if (r.status !== 201) await fail(r);
  return r.json() as Promise<NewIssueReply>;
}

// A split's sub-issues are tasks under the story, one per repository, ordered by
// edges (D198). These mirror domain.ValidateSplit, so the editor says what is
// wrong before the control plane refuses it.

// checkSplit says what keeps an edited split from being saved, or null.
export function checkSplit(items: PlanItem[], edges: PlanEdge[], repositories: string[]): string | null {
  if (items.length < 2) return "A split needs at least two sub-issues, one per repository.";
  const base = checkPlan(items);
  if (base) return base;
  const seen = new Set<string>();
  for (const i of items) {
    const repo = (i.repository ?? "").trim().toLowerCase();
    if (repo === "") return `Choose the repository of "${i.title.trim().slice(0, 30)}".`;
    if (!repositories.some((r) => r.toLowerCase() === repo)) return `"${i.repository}" is not a repository of this project.`;
    if (seen.has(repo)) return `${i.repository} has two sub-issues; a split has one per repository.`;
    seen.add(repo);
    if (new TextEncoder().encode(i.contract ?? "").length > MAX_ITEM_BODY) return `The contract of "${i.title.slice(0, 30)}" is longer than ${MAX_ITEM_BODY} bytes.`;
  }
  return edgeCycle(items, edges) ? "The dependencies wait for each other in a circle." : null;
}

// edgeCycle says whether following the edges leads from a sub-issue back to it.
function edgeCycle(items: PlanItem[], edges: PlanEdge[]): boolean {
  const waits = new Map<string, Set<string>>(items.map((i) => [i.id, new Set<string>()]));
  for (const e of edges) waits.get(e.to)?.add(e.from);
  return hasCycle(waits);
}

// splitEdge is the edge that makes `to` wait for `from`, if there is one.
export const splitEdge = (edges: PlanEdge[], from: string, to: string): PlanEdge | undefined => edges.find((e) => e.from === from && e.to === to);

// canOrder says whether `to` may wait for `from`: they are two sub-issues, not
// ordered already in either direction, and the edge closes no circle.
export function canOrder(items: PlanItem[], edges: PlanEdge[], from: string, to: string): boolean {
  if (from === to || splitEdge(edges, from, to) || splitEdge(edges, to, from)) return false;
  return !edgeCycle(items, [...edges, { from, to, mode: "together" }]);
}

// setEdge adds the edge from -> to, or changes its mode.
export function setEdge(edges: PlanEdge[], from: string, to: string, mode: EdgeMode): PlanEdge[] {
  return splitEdge(edges, from, to) ? edges.map((e) => (e.from === from && e.to === to ? { ...e, mode } : e)) : [...edges, { from, to, mode }];
}

// dropEdge removes the edge from -> to.
export const dropEdge = (edges: PlanEdge[], from: string, to: string): PlanEdge[] => edges.filter((e) => !(e.from === from && e.to === to));

// removeSplitItem takes a sub-issue out with every edge to or from it.
export function removeSplitItem(items: PlanItem[], edges: PlanEdge[], id: string): { items: PlanItem[]; edges: PlanEdge[] } {
  return { items: items.filter((i) => i.id !== id), edges: edges.filter((e) => e.from !== id && e.to !== id) };
}

// repositoriesLeft are the project's repositories that no sub-issue is in yet.
export const repositoriesLeft = (items: PlanItem[], repositories: string[]): string[] =>
  repositories.filter((r) => !items.some((i) => (i.repository ?? "").toLowerCase() === r.toLowerCase()));

// newSplitItem is an empty sub-issue in a repository, with a free temporary name.
export function newSplitItem(items: PlanItem[], repository: string): PlanItem {
  let n = items.length + 1;
  while (items.some((i) => i.id === `p${n}`)) n++;
  return { id: `p${n}`, type: "task", title: "", body: "", repository, contract: "" };
}

export const EDGE_MODES: { value: EdgeMode; label: string; hint: string }[] = [
  { value: "together", label: "merge together", hint: "both are merged as one change set" },
  { value: "released", label: "after it is released", hint: "waits until the other is merged and released" },
];
