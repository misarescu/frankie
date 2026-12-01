import { expect, test } from "bun:test";
import { checksSummary, checkTone, queueAction, queueSince, setNote, shortRepo } from "./mergequeue";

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
