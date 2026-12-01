import { expect, test } from "bun:test";
import { effectiveRole, issueProject } from "./auth";
import { canManageMembers, memberChangeText, memberRoleText, putProjectMember } from "./members";

test("D173: a person's role in a project is their override, else their deployment role", () => {
  const me = { role: "member" as const, project_roles: { gc: "viewer" as const, mp: "admin" as const } };
  expect(effectiveRole(me, "gc")).toBe("viewer");
  expect(effectiveRole(me, "mp")).toBe("admin");
  expect(effectiveRole(me, "frk")).toBe("member");
  expect(effectiveRole(me)).toBe("member");
  expect(effectiveRole({ role: "viewer" }, "gc")).toBe("viewer");
  expect(effectiveRole(undefined, "gc")).toBeUndefined();
});

test("D173: an issue key names its project", () => {
  expect(issueProject("frk-42")).toBe("frk");
  expect(issueProject("gc-7")).toBe("gc");
  expect(issueProject("")).toBeUndefined();
  expect(issueProject(undefined)).toBeUndefined();
});

test("D173: a deployment admin or the project's admin manages its members", () => {
  expect(canManageMembers({ role: "admin" }, "gc")).toBe(true);
  expect(canManageMembers({ role: "viewer", project_roles: { gc: "admin" } }, "gc")).toBe(true);
  expect(canManageMembers({ role: "viewer", project_roles: { gc: "admin" } }, "mp")).toBe(false);
  expect(canManageMembers({ role: "member" }, "gc")).toBe(false);
  expect(canManageMembers(undefined, "gc")).toBe(false);
});

test("D173: the members list says which role applies and why", () => {
  expect(memberRoleText({ deployment_role: "member", role: null })).toBe("Member (deployment role)");
  expect(memberRoleText({ deployment_role: "viewer", role: "admin" })).toBe("Admin here, Viewer deployment-wide");
  expect(memberRoleText({ deployment_role: "member", role: "member" })).toBe("Member (same as the deployment role)");
});

test("D173: a role change reads in the settings history", () => {
  expect(memberChangeText("member_role:ana", "none", "admin")).toBe("ana's role changed from the deployment role to admin");
  expect(memberChangeText("member_role:ana", "viewer", "none")).toBe("ana's role changed from viewer to the deployment role");
  expect(memberChangeText("flag_cleanup_days", "1", "2")).toBeUndefined();
});

test("D173: setting puts the role, clearing deletes the override", async () => {
  const seen: { url: string; init?: RequestInit }[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => { seen.push({ url, init }); return new Response(null, { status: 204 }); };
  await putProjectMember(fetchFn, "gc", "u 1", "viewer");
  await putProjectMember(fetchFn, "gc", "u 1", null);
  expect(seen[0]!.url).toBe("/api/projects/gc/members/u%201");
  expect(seen[0]!.init?.method).toBe("PUT");
  expect(JSON.parse(String(seen[0]!.init?.body))).toEqual({ role: "viewer" });
  expect(seen[1]!.init?.method).toBe("DELETE");
  const refuse = async () => new Response("role member cannot perform this action", { status: 403 });
  await expect(putProjectMember(refuse, "gc", "u", "admin")).rejects.toThrow("cannot perform");
});
