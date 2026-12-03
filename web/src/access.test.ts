import { expect, test } from "bun:test";
import { accessNote, accessRows, defaultRole, holdsAll, noAccess, setProjectRole, toggleProject } from "./access";

test("D187: ticking a project gives it the default role, unticking drops it", () => {
  let a = toggleProject(noAccess, "gc", true, "member");
  a = toggleProject(a, "dum", true, "member");
  a = setProjectRole(a, "dum", "viewer");
  expect(a.projects).toEqual({ gc: "member", dum: "viewer" });
  expect(toggleProject(a, "gc", true, "admin").projects.gc).toBe("member");
  expect(toggleProject(a, "gc", false, "member").projects).toEqual({ dum: "viewer" });
  expect(noAccess.projects).toEqual({});
});

test("D187: the request carries each ticked project with its role, sorted", () => {
  expect(accessRows({ admin: false, projects: { gc: "member", dum: "viewer" } })).toEqual([{ project: "dum", role: "viewer" }, { project: "gc", role: "member" }]);
  expect(accessRows(noAccess)).toEqual([]);
});

test("D187: the form says what no project or an administrator means", () => {
  expect(accessNote({ admin: true, projects: {} })).toContain("every project");
  expect(accessNote(noAccess)).toContain("sees nothing");
  expect(accessNote({ admin: false, projects: { gc: "member" } })).toBe("");
});

test("D188: a new member defaults to member, else the first role", () => {
  expect(defaultRole([{ name: "viewer" }, { name: "member" }])).toBe("member");
  expect(defaultRole([{ name: "releaser-less" }])).toBe("releaser-less");
  expect(defaultRole([])).toBe("viewer");
});

test("D205: a manager gives and changes only roles within their own permissions", () => {
  const admin = { permissions: ["project.view", "members.manage"] };
  const member = { permissions: ["project.view", "issues.run"] };
  const held = ["project.view", "issues.run", "members.manage"];
  expect(holdsAll(false, held, member)).toBe(true);
  expect(holdsAll(false, ["project.view", "issues.run"], admin)).toBe(false);
  expect(holdsAll(false, held, undefined)).toBe(false);
  expect(holdsAll(true, [], admin)).toBe(true);
});
