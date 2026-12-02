import { expect, test } from "bun:test";
import type { Project } from "./issues";
import { deleteProject, deleteSummary, getProjectDeletion, issuesText, nameProblem, renameProject } from "./projects-admin";

const project = (name: string, key = "x"): Project => ({ id: key, name, key_prefix: key, repositories: [] });

test("D183: a name is kept when it is new, non-empty and short", () => {
  const others = [project("Goodreads", "gc"), project("Frankie", "frk")];
  expect(nameProblem("  Library ", "Frankie", others)).toBe("");
  expect(nameProblem("   ", "Frankie", others)).toBe("Enter a name.");
  expect(nameProblem("Goodreads", "Frankie", others)).toBe("Another project has this name.");
  expect(nameProblem("Frankie", "Frankie", others)).toBe(""); // its own name is no clash
  expect(nameProblem("é".repeat(100), "Frankie", others)).toBe("");
  expect(nameProblem("é".repeat(101), "Frankie", others)).toBe("A name is at most 100 characters.");
});

test("D183: the issues column says how many are open of how many", () => {
  expect(issuesText({ issue_count: 14, open_issues: 2 })).toBe("2 open of 14");
  expect(issuesText({ issue_count: 3, open_issues: 0 })).toBe("0 open of 3");
  expect(issuesText({ issue_count: 0, open_issues: 0 })).toBe("None");
  expect(issuesText({})).toBe("None"); // an older control plane sends no counts
});

test("D183: the delete dialog says what goes and what stays, or what must finish first", () => {
  const p = { name: "Mischu", repositories: [] };
  expect(deleteSummary(p, { blockers: [], issues: 0, repositories: 0 })).toBe("It has no issues.");
  expect(deleteSummary(p, { blockers: [], issues: 1, repositories: 1 })).toBe(
    "Its 1 issue, with their runs, change requests, releases and flags, are deleted. Its repository stays registered, linked to no project.");
  expect(deleteSummary(p, { blockers: [], issues: 5, repositories: 2 })).toContain("Its 2 repositories stay registered");
  expect(deleteSummary(p, { blockers: ["1 run in progress", "2 open change requests"], issues: 5, repositories: 2 })).toBe(
    "Mischu cannot be deleted while it has 1 run in progress, 2 open change requests.");
});

type Seen = { url: string; init?: RequestInit };
const recorder = (status = 200, body = "{}") => {
  const seen: Seen[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => {
    seen.push({ url, init });
    return new Response(status === 204 ? null : body, { status });
  };
  return { seen, fetchFn };
};

test("D183: rename, check and delete call the project's routes by its key prefix", async () => {
  const { seen, fetchFn } = recorder();
  await renameProject(fetchFn, "g c", "  New name ");
  await getProjectDeletion(fetchFn, "gc");
  const del = recorder(204);
  await deleteProject(del.fetchFn, "gc");
  expect(seen.map((s) => `${s.init?.method} ${s.url}`)).toEqual(["PATCH /api/projects/g%20c", "GET /api/projects/gc/deletion"]);
  expect(JSON.parse(String(seen[0]!.init?.body))).toEqual({ name: "New name" });
  expect(del.seen.map((s) => `${s.init?.method} ${s.url}`)).toEqual(["DELETE /api/projects/gc"]);
});

test("D183: a refused delete throws the API's reason", async () => {
  const { fetchFn } = recorder(409, "the project has work in progress: 1 run in progress\n");
  await expect(deleteProject(fetchFn, "gc")).rejects.toThrow("the project has work in progress: 1 run in progress");
});
