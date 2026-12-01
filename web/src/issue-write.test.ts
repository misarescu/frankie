import { expect, test } from "bun:test";
import type { IssueSummary } from "./issues";
import { blockerChoices, canWriteIssues, checkNewIssue, createIssue, parentChoices, parentTypes, parseLabels, relationsSupported } from "./issue-write";

const issue = (key: string, over: Partial<IssueSummary> = {}): IssueSummary => ({
  key, number: Number(key.split("-")[1]), type: "task", title: `title of ${key}`, status: "draft", priority: 0,
  depends_on: [], labels: [], cost_usd: 0, total_cost_usd: 0, source_ref: `https://github.com/o/r/issues/${key.split("-")[1]}`, ...over,
});

test("parentTypes follow the hierarchy", () => {
  expect(parentTypes("epic")).toEqual([]);
  expect(parentTypes("story")).toEqual(["epic"]);
  expect(parentTypes("task")).toEqual(["epic", "story"]);
  expect(parentTypes("bug")).toEqual(["epic", "story"]);
});

test("parentChoices are unfinished issues of a fitting type that exist on the host", () => {
  const all = [
    issue("gc-1", { type: "epic" }),
    issue("gc-2", { type: "story", parent: "gc-1" }),
    issue("gc-3"),
    issue("gc-4", { type: "epic", status: "merged" }),
    issue("gc-5", { type: "epic", source_ref: undefined }),
  ];
  expect(parentChoices("story", all).map((i) => i.key)).toEqual(["gc-1"]);
  expect(parentChoices("task", all).map((i) => i.key)).toEqual(["gc-1", "gc-2"]);
  expect(parentChoices("epic", all)).toEqual([]);
});

test("blockerChoices filter by key or title and skip finished and local issues", () => {
  const all = [issue("gc-1"), issue("gc-2", { title: "Search books" }), issue("gc-3", { status: "canceled" }), issue("gc-4", { source_ref: undefined })];
  expect(blockerChoices(all).map((i) => i.key)).toEqual(["gc-1", "gc-2"]);
  expect(blockerChoices(all, " SEARCH ").map((i) => i.key)).toEqual(["gc-2"]);
  expect(blockerChoices(all, "gc-1").map((i) => i.key)).toEqual(["gc-1"]);
});

test("the form is checked before it is sent", () => {
  expect(checkNewIssue({ type: "task", title: "  " })).toMatch(/title/);
  expect(checkNewIssue({ type: "epic", title: "t", parent_key: "gc-1" })).toMatch(/root/);
  expect(checkNewIssue({ type: "task", title: "x".repeat(257) })).toMatch(/longer/);
  expect(checkNewIssue({ type: "task", title: "t", parent_key: "gc-1" })).toBeNull();
});

test("labels are read from a comma list, distinct and trimmed", () => {
  expect(parseLabels(" a, B ,,b, c ")).toEqual(["a", "B", "c"]);
  expect(parseLabels("")).toEqual([]);
});

test("relations are written only where the host keeps them", () => {
  expect(relationsSupported({ provider: "github" })).toBe(true);
  expect(relationsSupported({ provider: undefined })).toBe(true);
  expect(relationsSupported({ provider: "gitlab" })).toBe(false);
  expect(canWriteIssues({ repository: "o/r" })).toBe(true);
  expect(canWriteIssues({ repository: undefined })).toBe(false);
});

test("createIssue posts to the project and returns the new issue", async () => {
  let call: { url: string; init?: RequestInit } | undefined;
  const reply = { key: "gc-9", warning: "no sub-issues" };
  const fetchFn = async (url: string, init?: RequestInit) => {
    call = { url, init };
    return new Response(JSON.stringify(reply), { status: 201 });
  };
  const got = await createIssue(fetchFn, "gc", { type: "task", title: " Add search ", body: "b", parent_key: "gc-1", blocked_by_keys: ["gc-2"] });
  expect(got.key).toBe("gc-9");
  expect(got.warning).toBe("no sub-issues");
  expect(call?.url).toBe("/api/projects/gc/issues");
  expect(call?.init?.method).toBe("POST");
  expect(JSON.parse(String(call?.init?.body))).toEqual({ type: "task", title: "Add search", body: "b", parent_key: "gc-1", blocked_by_keys: ["gc-2"] });
});

test("createIssue says why in the API's words, and checks first", async () => {
  const refused = async () => new Response("parent_key: no issue gc-999 in this project\n", { status: 400 });
  await expect(createIssue(refused, "gc", { type: "task", title: "t", body: "", parent_key: "gc-999" })).rejects.toThrow("no issue gc-999");
  let called = false;
  const never = async () => { called = true; return new Response("", { status: 201 }); };
  await expect(createIssue(never, "gc", { type: "task", title: " ", body: "" })).rejects.toThrow("title");
  expect(called).toBe(false);
});
