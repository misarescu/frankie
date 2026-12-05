import { expect, test } from "bun:test";
import { batchTitle, checksSummary, checkTone, doingNow, fillingNote, queueBadge, mergedState, queueAction, queueSince, revertIssue, revertNote, setNote, shortRepo, splitBatch, type QueueEntry } from "./mergequeue";

test("D156: each state says what the queue does or waits on", () => {
  expect(queueAction({ state: "waiting" })).toBe("Waiting for the entries ahead");
  expect(queueAction({ state: "starting" })).toBe("Checking the change request");
  expect(queueAction({ state: "updating" }, "main")).toBe("Updating the branch with main");
  expect(queueAction({ state: "updating", tries: 2 }, "main")).toBe("Updating the branch with main (try 2)");
  expect(queueAction({ state: "gates", step: "checks" })).toBe("Re-running the checks gate on the updated commit");
  expect(queueAction({ state: "ci" })).toBe("Waiting for the repo's CI");
  expect(queueAction({ state: "merging" })).toBe("Merging");
});

test("a waiting entry's time is when it joined", () => {
  expect(queueSince({ state: "waiting" })).toBe("in the queue since");
  expect(queueSince({ state: "ci" })).toBe("since");
});

test("checks are summarized and toned by state", () => {
  expect(checksSummary([{ name: "a", state: "success" }, { name: "b", state: "pending" }])).toBe("1 of 2 checks passed");
  expect(checksSummary([{ name: "a", state: "success" }])).toBe("1 of 1 check passed");
  expect(["success", "failure", "pending", "skipped"].map(checkTone)).toEqual(["ok", "bad", "warn", "neutral"]);
});

test("M15, D179: a green member of a change set says what it waits for", () => {
  expect(queueAction({ state: "held", waiting_for: ["acme/web"] })).toBe("Green, holding the head of the queue until web is green");
  expect(queueAction({ state: "held", waiting_for: ["acme/web", "acme/ios"] })).toBe("Green, holding the head of the queue until web and ios are green");
  expect(queueAction({ state: "held" })).toBe("Green, holding the head of the queue");
  expect(shortRepo("acme/web")).toBe("web");
  expect(shortRepo("web")).toBe("web");
});

test("a change set's member lists what it merges with; a revert says what it is", () => {
  const api = { set_id: "s1", repo: "acme/api", set_repos: ["acme/api", "acme/web"] };
  expect(setNote(api)).toBe("Merges with web, in the project's order");
  expect(setNote({ ...api, set_repos: ["acme/api"] })).toBeUndefined();
  expect(setNote({ repo: "acme/api" })).toBeUndefined();
  expect(setNote({ ...api, revert: true })).toBe("Takes a merged change request back out");
});

const entry = (n: number, extra: Partial<QueueEntry> = {}): QueueEntry => ({
  position: n, issue_key: `x-${n}`, issue_title: "t", change_request_number: n, state: "waiting", ...extra,
});

test("M16, D206: the entries tested together are grouped, those behind them are not", () => {
  const es = [
    entry(1, { state: "merging", batch_position: 1, batch_size: 3, candidate_sha: "aaa" }),
    entry(2, { state: "green", batch_position: 2, batch_size: 3, candidate_sha: "bbb" }),
    entry(3, { state: "syncing", batch_position: 3, batch_size: 3, candidate_sha: "ccc" }),
    entry(4),
  ];
  const { batch, rest } = splitBatch(es);
  expect(batch.map((e) => e.issue_key)).toEqual(["x-1", "x-2", "x-3"]);
  expect(rest.map((e) => e.issue_key)).toEqual(["x-4"]);
  expect(batchTitle(batch.length)).toBe("Batch of 3, tested together");
  expect(splitBatch([entry(1), entry(2)])).toEqual({ batch: [], rest: [entry(1), entry(2)] });
});

test("M16: batch states say what the entry waits on", () => {
  expect(queueAction({ state: "green" })).toBe("Green, waiting for the entries before it to merge");
  expect(queueAction({ state: "syncing" }, "main")).toBe("Syncing the branch with main after the entries before it");
  expect(queueAction({ state: "resetting" })).toBe("Putting the branch back after its commit turned red");
  expect(fillingNote("14:05")).toBe("Waiting for more change requests to fill a batch, until 14:05");
});

test("D225: the panel above the queue shows the stages of the entry worked on", () => {
  const e = (over: Partial<QueueEntry>): QueueEntry => ({ position: 1, issue_key: "gc-110", issue_title: "Import CSV", change_request_number: 205, state: "waiting", ...over });
  expect(doingNow([])).toBeNull();
  expect(doingNow([e({ state: "waiting" })])).toBeNull();
  const ci = doingNow([e({ state: "ci" }), e({ position: 2, issue_key: "gc-111" })])!;
  expect(ci.title).toBe("gc-110 · Import CSV");
  expect(ci.steps.map((s) => s.state)).toEqual(["ok", "ok", "run", "idle"]);
  expect(ci.steps[2]!.detail).toBe("Waiting for the repo's CI");
  expect(ci.value).toBe(63);
  const held = doingNow([e({ state: "held" })])!;
  expect(held.steps.map((s) => s.state)).toEqual(["ok", "ok", "ok", "idle"]);
});

test("M16, D225: a batch shows each candidate as a step", () => {
  const e = (n: number, state: QueueEntry["state"]): QueueEntry => ({ position: n, issue_key: `gc-${n}`, issue_title: `T${n}`, change_request_number: n, state, batch_position: n, batch_size: 3 });
  const d = doingNow([e(1, "green"), e(2, "gates"), e(3, "waiting")])!;
  expect(d.title).toBe("testing a batch");
  expect(d.steps.map((s) => s.state)).toEqual(["ok", "run", "idle"]);
  expect(d.steps[0]!.detail).toBe("candidate 1 · green");
  expect(d.steps[2]!.detail).toBe("candidate 3 · waiting");
  expect(d.value).toBe(50);
});

test("D228: a merged change request says whether it was reverted or is being reverted", () => {
  expect(mergedState({ status: "merged", reverting: false })).toEqual({ label: "merged", tone: "ok" });
  expect(mergedState({ status: "merged", reverting: true })).toEqual({ label: "reverting", tone: "warn" });
  expect(mergedState({ status: "reverted", reverting: false })).toEqual({ label: "reverted", tone: "neutral" });
  expect(revertNote({ number: 201, issue_title: "Search by ISBN" }, "main"))
    .toBe("Frankie opens a change request that reverts #201 (Search by ISBN) on main. It goes through the merge queue like any other change.");
});

test("D228: a revert posts the reason and reads the reply; a refusal says why", async () => {
  const sent: { url: string; init?: RequestInit }[] = [];
  const ok = async (url: string, init?: RequestInit) => {
    sent.push({ url, init });
    return new Response(JSON.stringify({ key: "gc-109", number: 201, provider_ref: "u", repo: "acme/app" }), { status: 202 });
  };
  expect(await revertIssue(ok, "gc-109", "breaks search")).toEqual({ key: "gc-109", number: 201, provider_ref: "u", repo: "acme/app" });
  expect(sent[0]!.url).toBe("/api/issues/gc-109/revert");
  expect(JSON.parse(String(sent[0]!.init?.body))).toEqual({ reason: "breaks search" });
  const refused = async () => new Response("cannot revert gc-109: change request #201 was reverted already\n", { status: 409 });
  expect(revertIssue(refused, "gc-109", "x")).rejects.toThrow("cannot revert gc-109: change request #201 was reverted already");
});

test("a queue row wears a chip for its state, in batch or not", () => {
  expect(queueBadge({ state: "green", batch_position: 1 })).toEqual({ label: "green in batch", tone: "ok" });
  expect(queueBadge({ state: "green" }).label).toBe("green");
  expect(queueBadge({ state: "gates" })).toEqual({ label: "gates running", tone: "primary" });
  expect(queueBadge({ state: "waiting", batch_position: 3 }).label).toBe("waiting in batch");
  expect(queueBadge({ state: "held" }).wait).toBe(true);
});

test("the doing panel names the commit the work is tested on", () => {
  const e = (over: Partial<QueueEntry>): QueueEntry => ({ position: 1, issue_key: "gc-110", issue_title: "Import CSV", change_request_number: 205, state: "waiting", ...over });
  const batch = doingNow([e({ batch_position: 1, batch_size: 2, state: "green", candidate_sha: "aaaaaaa1" }), e({ position: 2, issue_key: "gc-111", batch_position: 2, batch_size: 2, state: "gates", candidate_sha: "bbbbbbb2" })])!;
  expect(batch.sha).toBe("bbbbbbb2");
  expect(doingNow([e({ state: "ci", head_sha: "ccccccc3" })])!.sha).toBe("ccccccc3");
});
