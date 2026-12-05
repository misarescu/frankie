import { expect, test } from "bun:test";
import { paths } from "./paths";

// D141's URLs; the default tab and view stay out of the URL.
test("paths", () => {
  expect(paths.board("gc")).toBe("/projects/gc/board");
  expect(paths.board("gc", { view: "graph", finished: 1 })).toBe("/projects/gc/board?view=graph&finished=1");
  expect(paths.board("gc", { view: "lanes" })).toBe("/projects/gc/board");
  expect(paths.board("gc", { view: "list" })).toBe("/projects/gc/board?view=list");
  expect(paths.backlog("gc")).toBe("/projects/gc/backlog");
  expect(paths.runs("frk")).toBe("/projects/frk/runs");
  expect(paths.runs("frk", "failed")).toBe("/projects/frk/runs?status=failed");
  expect(paths.releases("gc")).toBe("/projects/gc/releases");
  expect(paths.queue("gc")).toBe("/projects/gc/queue");
  expect(paths.flags("gc")).toBe("/projects/gc/flags");
  expect(paths.workflows("gc")).toBe("/projects/gc/workflows");
  expect(paths.workflows("gc", { workflow: "default-build" })).toBe("/projects/gc/workflows?workflow=default-build");
  expect(paths.workflows("gc", { role: "coder" })).toBe("/projects/gc/workflows?role=coder");
  expect(paths.workflows("gc", { workflow: "default-build", step: "checks" })).toBe("/projects/gc/workflows?workflow=default-build&step=checks");
  expect(paths.workflows("gc", { workflow: "default-build", view: "code", file: ".factory/workflows/default-build.yaml", step: "checks" })).toBe(
    "/projects/gc/workflows?workflow=default-build&view=code&file=.factory%2Fworkflows%2Fdefault-build.yaml");
  expect(paths.workflows("gc", { role: "coder", repo: "acme/mobile" })).toBe("/projects/gc/workflows?role=coder&repo=acme%2Fmobile");
  expect(paths.verify("gc")).toBe("/projects/gc/verify"); // M20, D252
  expect(paths.verifyRun("v 1")).toBe("/verify-runs/v%201");
  expect(paths.verifyRun("v1", "evidence-e1")).toBe("/verify-runs/v1#evidence-e1");
  expect(paths.projectSettings("gc")).toBe("/projects/gc/settings");
  expect(paths.issue("gc-83")).toBe("/issues/gc-83");
  expect(paths.issue("gc-83", "overview")).toBe("/issues/gc-83");
  expect(paths.issue("gc-83", "runs")).toBe("/issues/gc-83?tab=runs");
  expect(paths.run("0198f2a4-2222-7000-8000-000000000002")).toBe("/runs/0198f2a4-2222-7000-8000-000000000002");
  expect(paths.run("r1", "s 1")).toBe("/runs/r1?step=s%201");
  expect(paths.release("rel-1")).toBe("/releases/rel-1");
  expect(paths.projects()).toBe("/settings/projects");
  expect(paths.roles()).toBe("/settings/roles");
  expect(paths.driverCredentials()).toBe("/settings/driver-credentials");
  expect(paths.trackers()).toBe("/settings/trackers");
  expect(paths.approvals()).toBe("/approvals");
  expect(paths.approvals("spec")).toBe("/approvals?kind=spec");
  expect(paths.approvals("plan")).toBe("/approvals?kind=plan");
});
