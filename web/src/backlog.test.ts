import { expect, test } from "bun:test";
import { ageDays, backlogDone, backlogRows, drafts, nextSort, type BacklogSort } from "./backlog";
import type { IssueSummary } from "./issues";

const DAY = 24 * 60 * 60 * 1000;
const now = Date.parse("2026-12-04T12:00:00Z");

const draft = (key: string, days: number, over: Partial<IssueSummary> = {}): IssueSummary => ({
  key, number: Number(key.split("-")[1]), type: "task", title: key, status: "draft", priority: 0,
  depends_on: [], labels: [], cost_usd: 0, total_cost_usd: 0, created_at: new Date(now - days * DAY - 1000).toISOString(), ...over,
});

const issues = [
  draft("gc-21", 3, { title: "Export shelves as CSV", has_spec: true, labels: ["export"] }),
  draft("gc-22", 5, { title: "Dark cover placeholders" }),
  draft("gc-25", 1, { title: "Export shelves to CSV file", labels: ["export"] }),
  draft("gc-26", 16, { title: "Rate limit login attempts", has_spec: true }),
  draft("gc-30", 2, { type: "epic" }),
  draft("gc-33", 2, { parent: "gc-30", status: "ready" }),
  draft("gc-31", 2, { type: "story" }),
  draft("gc-32", 2, { parent: "gc-31" }),
  draft("gc-40", 0, { status: "ready" }),
];

const keys = (sort: BacklogSort, o: { query?: string; spec?: "any" | "none" | "written" } = {}) =>
  backlogRows(issues, { ...o, sort, now }).map((r) => r.issue.key);

// D227, D214: the backlog holds the drafts with no sub-issues, whatever their type
// label: an epic nobody has broken down yet is one.
test("drafts are the backlog's: drafts that are not parents", () => {
  expect(drafts(issues).map((i) => i.key)).toEqual(["gc-21", "gc-22", "gc-25", "gc-26", "gc-32"]);
  expect(drafts([draft("gc-50", 1, { type: "epic" })]).map((i) => i.key)).toEqual(["gc-50"]);
});

test("backlogRows sorts by age, key, title or spec, either way", () => {
  expect(keys({ key: "age", dir: 1 })).toEqual(["gc-25", "gc-32", "gc-21", "gc-22", "gc-26"]);
  expect(keys({ key: "age", dir: -1 })).toEqual(["gc-26", "gc-22", "gc-21", "gc-32", "gc-25"]);
  expect(keys({ key: "key", dir: -1 })).toEqual(["gc-32", "gc-26", "gc-25", "gc-22", "gc-21"]);
  expect(keys({ key: "title", dir: 1 })[0]).toBe("gc-22");
  expect(keys({ key: "spec", dir: -1 }).slice(0, 2)).toEqual(["gc-21", "gc-26"]);
});

test("backlogRows searches and filters by spec", () => {
  expect(keys({ key: "key", dir: 1 }, { query: "export" })).toEqual(["gc-21", "gc-25"]);
  expect(keys({ key: "key", dir: 1 }, { spec: "written" })).toEqual(["gc-21", "gc-26"]);
  expect(keys({ key: "key", dir: 1 }, { spec: "none", query: "csv" })).toEqual(["gc-25"]);
});

test("ageDays counts whole days and is 0 when unknown", () => {
  expect(ageDays(new Date(now - 3 * DAY - 5).toISOString(), now)).toBe(3);
  expect(ageDays(undefined, now)).toBe(0);
  expect(ageDays("not a date", now)).toBe(0);
});

test("nextSort flips the same column and starts another ascending", () => {
  expect(nextSort({ key: "age", dir: 1 }, "age")).toEqual({ key: "age", dir: -1 });
  expect(nextSort({ key: "age", dir: -1 }, "title")).toEqual({ key: "title", dir: 1 });
});

test("backlogDone says what an action did", () => {
  expect(backlogDone("ready", { changed: ["gc-1"] })).toBe("Marked ready: gc-1.");
  expect(backlogDone("archive", { changed: ["gc-1", "gc-2"] })).toBe("Archived gc-1, gc-2.");
  expect(backlogDone("merge", { changed: ["gc-25"], kept: "gc-21", warning: "commenting failed" })).toBe("Merged gc-25 into gc-21. commenting failed");
});
