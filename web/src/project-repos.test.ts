import { expect, test } from "bun:test";
import type { Repository } from "./connections";
import { changeText } from "./flags";
import { alsoIn, linkable, linkRepository, moved, orderRepositories, unlinkRepository, type ProjectRepo } from "./project-repos";

const repo = (id: string, primary = false, position = 0): ProjectRepo => ({ id, full_name: `acme/${id}`, base_branch: "main", provider: "github", primary, position });
const registered = (name: string, ...projects: string[]) =>
  ({ id: name, full_name: name, projects: projects.map((key_prefix) => ({ id: key_prefix, name: key_prefix, key_prefix, primary: false })) }) as unknown as Repository;

test("D190: a project can link every registered repository it does not have, by name, one other projects have too", () => {
  const all = [registered("acme/web", "p1"), registered("acme/mobile"), registered("acme/api"), registered("acme/app", "p2"), registered("acme/lib", "p1", "p2")];
  expect(linkable(all, "p1").map((r) => r.full_name)).toEqual(["acme/api", "acme/app", "acme/mobile"]);
  expect(linkable(all, "p3").map((r) => r.full_name)).toEqual(["acme/api", "acme/app", "acme/lib", "acme/mobile", "acme/web"]);
  expect(linkable([], "p1")).toEqual([]);
});

test("D190: a repository says which other projects it is in", () => {
  expect(alsoIn(undefined)).toBe("");
  expect(alsoIn([])).toBe("");
  expect(alsoIn([{ name: "Mobile", key_prefix: "mob" }, { name: "Api", key_prefix: "api" }])).toBe("Also in Mobile (MOB), Api (API)");
});

test("M15 D172: moving a repository swaps it with its neighbour and goes no further than the ends", () => {
  const repos = [repo("a", true), repo("b"), repo("c")];
  expect(moved(repos, 1, -1)).toEqual(["b", "a", "c"]);
  expect(moved(repos, 1, 1)).toEqual(["a", "c", "b"]);
  expect(moved(repos, 0, -1)).toEqual(["a", "b", "c"]);
  expect(moved(repos, 2, 1)).toEqual(["a", "b", "c"]);
  expect(moved(repos, 5, -1)).toEqual(["a", "b", "c"]);
  expect(moved([], 0, 1)).toEqual([]);
  expect(repos.map((r) => r.id)).toEqual(["a", "b", "c"]); // the list itself is not changed
});

test("M15 D172: the settings history words the repository changes", () => {
  const c = (setting: string, from: string, to: string) => ({ setting, from, to, by: "ana", at: "2026-12-01T00:00:00Z" });
  expect(changeText(c("repository_linked", "", "acme/mobile"))).toBe("acme/mobile linked");
  expect(changeText(c("repository_unlinked", "acme/mobile", ""))).toBe("acme/mobile unlinked");
  expect(changeText(c("repository_order", "acme/app, acme/mobile", "acme/mobile, acme/app"))).toBe(
    "Repository order changed from acme/app, acme/mobile to acme/mobile, acme/app",
  );
});

type Seen = { url: string; init?: RequestInit };
const recorder = (status = 200, body = "[]") => {
  const seen: Seen[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => {
    seen.push({ url, init });
    return new Response(body, { status });
  };
  return { seen, fetchFn };
};

test("M15 D172: linking, unlinking and ordering call the project's repository routes", async () => {
  const { seen, fetchFn } = recorder();
  await linkRepository(fetchFn, "gc", "r1");
  await unlinkRepository(fetchFn, "gc", "r 2");
  await orderRepositories(fetchFn, "gc", ["r2", "r1"]);
  expect(seen.map((s) => `${s.init?.method} ${s.url}`)).toEqual([
    "POST /api/projects/gc/repositories",
    "DELETE /api/projects/gc/repositories/r%202",
    "PUT /api/projects/gc/repositories/order",
  ]);
  expect(JSON.parse(String(seen[0]?.init?.body))).toEqual({ repository_id: "r1" });
  expect(seen[1]?.init?.body).toBeUndefined();
  expect(JSON.parse(String(seen[2]?.init?.body))).toEqual({ ids: ["r2", "r1"] });
});

test("M15 D172: a refused change says why", async () => {
  const refused = recorder(409, "the primary repository carries the project's issues and .factory/, so it stays linked\n");
  await expect(unlinkRepository(refused.fetchFn, "gc", "r1")).rejects.toThrow("the primary repository carries");
  const forbidden = recorder(403, "");
  await expect(linkRepository(forbidden.fetchFn, "gc", "r1")).rejects.toThrow("status 403");
});
