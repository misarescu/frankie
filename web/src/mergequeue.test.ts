import { expect, test } from "bun:test";
import { batchTitle, checksSummary, checkTone, fillingNote, queueAction, queueSince, setNote, shortRepo, splitBatch, type QueueEntry } from "./mergequeue";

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
