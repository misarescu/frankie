import { expect, test } from "bun:test";
import { activeNav, entityProject, navItems, pageEntity, phoneTab, switchProjectHref } from "./nav";

test("the sidebar marks the section a page belongs to", () => {
  expect(activeNav("/projects/gc/board")).toBe("board");
  expect(activeNav("/issues/gc-83")).toBe("board");
  expect(activeNav("/projects/gc/runs")).toBe("runs");
  expect(activeNav("/runs/r1")).toBe("runs");
  expect(activeNav("/projects/gc/queue")).toBe("queue");
  expect(activeNav("/projects/gc/releases")).toBe("releases");
  expect(activeNav("/projects/gc/verify")).toBe("verify"); // M20, D252
  expect(activeNav("/verify-runs/v1")).toBe("verify");
  expect(activeNav("/projects/gc/flags")).toBe("flags");
  expect(activeNav("/projects/gc/previews")).toBe("previews");
  expect(activeNav("/projects/gc/workflows?role=coder")).toBe("workflows");
  expect(activeNav("/projects/gc/settings")).toBe("project-settings");
  expect(activeNav("/releases/x")).toBe("releases");
  expect(activeNav("/approvals")).toBe("approvals");
  expect(activeNav("/settings/account")).toBe("account");
  expect(activeNav("/settings/projects")).toBe("projects");
  expect(activeNav("/settings/connections")).toBe("connections");
  expect(activeNav("/settings/providers")).toBe("providers");
  expect(activeNav("/settings/driver-credentials")).toBe("driver-credentials");
  expect(activeNav("/settings/trackers")).toBe("trackers");
  expect(activeNav("/settings/users")).toBe("users");
  expect(activeNav("/settings/roles")).toBe("roles");
  expect(activeNav("/no/such")).toBeUndefined();
});

test("project pages link to the current project, or home without one", () => {
  expect(navItems.map((i) => i.href("gc"))).toEqual(["/projects/gc/board", "/projects/gc/backlog", "/projects/gc/runs", "/approvals", "/projects/gc/queue", "/projects/gc/releases", "/projects/gc/verify", "/projects/gc/previews", "/projects/gc/flags", "/projects/gc/workflows", "/projects/gc/settings"]);
  expect(navItems.map((i) => i.href(undefined))).toEqual(["/", "/", "/", "/approvals", "/", "/", "/", "/", "/", "/", "/"]);
});

test("switchProjectHref keeps the page, its view and filter, and opens the board elsewhere", () => {
  expect(switchProjectHref("/projects/gc/runs?status=failed", "frk")).toBe("/projects/frk/runs?status=failed");
  expect(switchProjectHref("/projects/gc/board?view=graph&finished=1", "frk")).toBe("/projects/frk/board?view=graph&finished=1");
  expect(switchProjectHref("/projects/gc/releases", "frk")).toBe("/projects/frk/releases");
  expect(switchProjectHref("/projects/gc/queue", "frk")).toBe("/projects/frk/queue");
  expect(switchProjectHref("/projects/gc/flags", "frk")).toBe("/projects/frk/flags");
  expect(switchProjectHref("/projects/gc/verify", "frk")).toBe("/projects/frk/verify");
  expect(switchProjectHref("/projects/gc/workflows?role=coder", "frk")).toBe("/projects/frk/workflows?role=coder");
  expect(switchProjectHref("/projects/gc/settings", "frk")).toBe("/projects/frk/settings");
  expect(switchProjectHref("/projects/gc", "frk")).toBe("/projects/frk/board");
  expect(switchProjectHref("/issues/gc-12", "frk")).toBe("/projects/frk/board");
  expect(switchProjectHref("/approvals?kind=gate", "frk")).toBe("/projects/frk/board");
});

test("M9: a page belongs to the project of what it shows", () => {
  expect(pageEntity("/projects/gc/board")).toEqual({ kind: "project", prefix: "gc" });
  expect(pageEntity("/issues/frk-12")).toEqual({ kind: "issue", prefix: "frk" });
  expect(pageEntity("/runs/r1")).toEqual({ kind: "run", id: "r1" });
  expect(pageEntity("/releases/x?y=1")).toEqual({ kind: "release", id: "x" });
  expect(pageEntity("/verify-runs/v1#evidence-e1")).toEqual({ kind: "verify-run", id: "v1" });
  expect(pageEntity("/approvals")).toBeUndefined();
  expect(pageEntity("/")).toBeUndefined();
});

test("M9: the shell shows a run's or a release's project once it loads", () => {
  const projects = [{ name: "misarescu/Goodreads-Clone", key_prefix: "gc" }, { name: "misarescu/Frankie", key_prefix: "frk" }];
  expect(entityProject(pageEntity("/issues/gc-83"), projects)).toBe("gc");
  expect(entityProject(pageEntity("/issues/zz-1"), projects)).toBeUndefined();
  expect(entityProject(pageEntity("/projects/frk/runs"), projects)).toBe("frk");
  const run = pageEntity("/runs/r1");
  expect(entityProject(run, projects)).toBeUndefined();
  expect(entityProject(run, projects, { run: { IssueKey: "gc-83" } })).toBe("gc");
  expect(entityProject(run, projects, { run: { IssueKey: "", ReleaseID: "rel" } })).toBeUndefined();
  expect(entityProject(run, projects, { run: { IssueKey: "", ReleaseID: "rel" }, release: { project: "misarescu/Goodreads-Clone" } })).toBe("gc");
  expect(entityProject(run, projects, { run: { IssueKey: "", PreviewCheckRepo: "misarescu/Frankie" } })).toBe("frk");
  expect(entityProject(run, projects, { run: { IssueKey: "", PreviewCheckRepo: "elsewhere/app" } })).toBeUndefined();
  expect(entityProject(pageEntity("/releases/rel"), projects, { release: { project: "misarescu/Frankie" } })).toBe("frk");
  expect(entityProject(pageEntity("/approvals"), projects)).toBeUndefined();
  // M20: a Verify run, and the agent run that drove it, belong to the Verify run's project.
  const verifyRun = pageEntity("/verify-runs/v1");
  expect(entityProject(verifyRun, projects)).toBeUndefined();
  expect(entityProject(verifyRun, projects, { verifyRun: { project: "frk" } })).toBe("frk");
  expect(entityProject(run, projects, { run: { IssueKey: "" }, verifyRun: { project: "gc" } })).toBe("gc");
});

test("D225: a phone's tab bar lights the tab a page belongs to", () => {
  expect(phoneTab("/projects/gc/board")).toBe("board");
  expect(phoneTab("/issues/gc-83")).toBe("board");
  expect(phoneTab("/runs/r1")).toBe("board");
  expect(phoneTab("/projects/gc/runs")).toBe("board");
  expect(phoneTab("/projects/gc/backlog")).toBe("board");
  expect(phoneTab("/approvals")).toBe("approvals");
  expect(phoneTab("/projects/gc/queue")).toBe("queue");
  expect(phoneTab("/releases/x")).toBe("releases");
  expect(phoneTab("/settings/roles")).toBe("account");
  expect(phoneTab("/projects/gc/flags")).toBeUndefined();
  expect(phoneTab("/projects/gc/workflows")).toBeUndefined();
});
