import { expect, test } from "bun:test";
import { isActive, rail, statusLabel, statusTone } from "./status";

test("status tones and labels follow the mockup", () => {
  expect(statusTone("awaiting_human")).toBe("warn");
  expect(statusLabel("awaiting_human")).toBe("waiting for you");
  expect(statusTone("merged")).toBe("ok");
  expect(statusTone("failed")).toBe("bad");
  expect(statusTone("ready")).toBe("outline");
  expect(statusLabel("rolled_back")).toBe("rolled back");
  expect(statusLabel("not started")).toBe("not started");
  expect(statusTone("passed")).toBe("ok"); // M20: a Verify run's statuses
  expect(statusTone("inconclusive")).toBe("warn");
  expect(statusTone("error")).toBe("bad");
  expect(statusTone("something_new")).toBe("neutral");
  expect(statusLabel("something_new_here")).toBe("something new here");
});

test("only statuses that move on by themselves pulse", () => {
  expect(isActive("running")).toBe(true);
  expect(isActive("refining")).toBe(true);
  expect(isActive("awaiting_human")).toBe(false);
  expect(isActive("merged")).toBe(false);
});

// M18 (D223): progress rails.
test("rail: current flows while parts run or wait for a person", () => {
  expect(rail(["merged", "running", "ready"])).toEqual({ value: 100 / 3, state: "running" });
  expect(rail(["succeeded", "awaiting_human", "not started"]).state).toBe("running");
});

test("rail: green once every part finished, red when one failed", () => {
  expect(rail(["merged", "released", "canceled"])).toEqual({ value: 100, state: "done" });
  expect(rail(["succeeded", "skipped"]).state).toBe("done");
  expect(rail(["merged", "failed", "running"]).state).toBe("failed");
  expect(rail(["succeeded", "rolled_back"]).state).toBe("failed");
});

test("rail: still when nothing moves, nothing is there, or every part was dropped", () => {
  expect(rail(["ready", "draft"])).toEqual({ value: 0, state: "idle" });
  expect(rail([])).toEqual({ value: 0, state: "idle" });
  expect(rail(["canceled", "canceled"])).toEqual({ value: 100, state: "idle" });
});

// M21 (D271): an issue done without a change reads as finished, like merged.
test("done is a finished status", () => {
  expect(statusTone("done")).toBe("ok");
  expect(statusLabel("done")).toBe("done");
  expect(isActive("done")).toBe(false);
  expect(rail(["done", "merged", "canceled"])).toEqual({ value: 100, state: "done" });
  expect(rail(["done", "running"]).value).toBe(50);
});
