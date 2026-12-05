import { expect, test } from "bun:test";
import { ApiError, getJSON, issueQuery, keys, modelsQuery, verifyQuery, verifyRunQuery, verifyRunsQuery, workflowCheckQuery, workflowsQuery } from "./queries";

const answer = (status: number, body: string) => (async () => new Response(body, { status })) as unknown as typeof fetch;

test("getJSON returns what the API answered", async () => {
  expect(await getJSON("/api/runs", answer(200, '[{"ID":"r1"}]'))).toEqual([{ ID: "r1" }]);
});

test("getJSON says the control plane is down when the web server answers 502", async () => {
  const e = await getJSON("/api/runs", answer(502, "bad gateway")).catch((e: ApiError) => e);
  expect(e).toBeInstanceOf(ApiError);
  expect((e as ApiError).status).toBe(502);
  expect((e as ApiError).message).toBe("the control plane is not reachable");
});

test("getJSON carries the API's message, or the status without one", async () => {
  expect((await getJSON("/api/issues/x", answer(404, "no such issue\n")).catch((e: Error) => e) as Error).message).toBe("no such issue");
  expect((await getJSON("/api/issues/x", answer(500, "")).catch((e: Error) => e) as Error).message).toBe("status 500");
});

test("getJSON says when the web server itself did not answer", async () => {
  const down = (async () => { throw new TypeError("Failed to fetch"); }) as unknown as typeof fetch;
  const e = (await getJSON("/api/runs", down).catch((e: ApiError) => e)) as ApiError;
  expect(e.status).toBe(0);
  expect(e.message).toContain("did not answer");
});

// D141: the query keys are shared by every page; they are part of the contract.
test("query keys", () => {
  expect(keys.issues("verify/demo")).toEqual(["issues", "verify/demo"]);
  expect(keys.runEvents("r1")).toEqual(["run", "r1", "events"]);
  expect([...issueQuery("gc-1").queryKey]).toEqual(["issue", "gc-1"]);
});

// M14 D169: the editor's reads and checks have their own keys, under one prefix
// that a save refreshes.
test("M14: the workflow editor's query keys share a prefix", () => {
  expect([...workflowsQuery("vfy").queryKey]).toEqual(["workflows", "vfy"]);
  const files = [{ path: ".factory/roles/coder.yaml", content: "x" }];
  expect([...workflowCheckQuery("vfy", "abc", files).queryKey]).toEqual(["workflows", "vfy", "check", "abc", files]);
  // M15.1: another repository of the project reads and checks under its own keys.
  expect([...workflowsQuery("vfy", "acme/mobile").queryKey]).toEqual(["workflows", "vfy", "acme/mobile"]);
  expect([...workflowCheckQuery("vfy", "abc", files, "acme/mobile").queryKey]).toEqual(["workflows", "vfy", "check", "abc", files, "acme/mobile"]);
  expect(workflowCheckQuery("vfy", "abc", []).enabled).toBe(false);
  expect(workflowCheckQuery("vfy", "abc", files).enabled).toBe(true);
});

// GET /api/models answers the served models and the platform default (D166);
// the query hands the page that body as it is, and a failure stays an error.
test("M14: the model query reads GET /api/models", async () => {
  const run = async (status: number, body: string) => {
    const real = globalThis.fetch;
    globalThis.fetch = answer(status, body);
    try {
      return await (modelsQuery().queryFn as unknown as () => Promise<unknown>)();
    } finally {
      globalThis.fetch = real;
    }
  };
  const catalog = {
    models: [{ ref: "anthropic/claude-sonnet-5-5", model: "claude-sonnet-5-5", provider: "anthropic", kind: "anthropic", api: "anthropic" }],
    default: "anthropic/claude-sonnet-5-5",
  };
  expect(await run(200, JSON.stringify(catalog))).toEqual(catalog);
  const e = await run(500, "boom").catch((e: unknown) => e);
  expect(e).toBeInstanceOf(ApiError);
  expect((e as ApiError).status).toBe(500);
});

// M20, D252: the Verify pages read three resources and follow a run that goes.
test("M20: the Verify queries have their own keys and poll only while a run goes", () => {
  expect([...verifyQuery("gc").queryKey]).toEqual(["verify", "gc"]);
  expect([...verifyRunsQuery("gc").queryKey]).toEqual(["verify", "gc", "runs", ""]);
  expect([...verifyRunsQuery("gc", "staging").queryKey]).toEqual(["verify", "gc", "runs", "staging"]);
  expect([...verifyRunQuery("v1").queryKey]).toEqual(["verify-run", "v1"]);
  const interval = (q: { refetchInterval?: unknown }, data: unknown) => (q.refetchInterval as (x: { state: { data: unknown } }) => unknown)({ state: { data } });
  const run = (status: string) => ({ status });
  expect(interval(verifyRunQuery("v1"), undefined)).toBe(3_000);
  expect(interval(verifyRunQuery("v1"), run("running"))).toBe(3_000);
  expect(interval(verifyRunQuery("v1"), run("failed"))).toBe(false);
  expect(interval(verifyRunsQuery("gc"), [run("passed"), run("queued")])).toBe(3_000);
  expect(interval(verifyRunsQuery("gc"), [run("passed")])).toBe(15_000);
  expect(interval(verifyQuery("gc"), { targets: [{ latest: run("running") }] })).toBe(3_000);
  expect(interval(verifyQuery("gc"), { targets: [{ latest: run("passed") }, {}] })).toBe(15_000);
});
