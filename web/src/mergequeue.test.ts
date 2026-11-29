import { expect, test } from "bun:test";
import { checksSummary, checkTone, queueAction, queueSince } from "./mergequeue";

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
