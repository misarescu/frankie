import { expect, test } from "bun:test";
import { createRole, deleteBlocker, deleteRole, membersText, permissionLabels, roleBody, roleNameProblem, saveRole, togglePermission, withView } from "./roles";

const catalogue = [
  { key: "project.view", label: "See the project", description: "" },
  { key: "issues.run", label: "Start issues", description: "" },
  { key: "gates.releases", label: "Decide release gates", description: "" },
];

test("D188: a role name is a lowercase slug no other role has", () => {
  expect(roleNameProblem("", [])).toBe("Enter a name.");
  expect(roleNameProblem("Releaser", [])).toContain("lowercase");
  expect(roleNameProblem("1st", [])).toContain("lowercase");
  expect(roleNameProblem("a".repeat(33), [])).toContain("32");
  expect(roleNameProblem("member", ["member", "viewer"])).toBe("Another role has this name.");
  expect(roleNameProblem(" releaser-less ", ["member"])).toBe("");
});

test("D188: project.view is always in a role, and permissions keep the catalogue order", () => {
  expect(withView([], catalogue)).toEqual(["project.view"]);
  expect(withView(["gates.releases", "issues.run"], catalogue)).toEqual(["project.view", "issues.run", "gates.releases"]);
  expect(togglePermission(["project.view"], "issues.run", true, catalogue)).toEqual(["project.view", "issues.run"]);
  expect(togglePermission(["project.view", "issues.run"], "issues.run", false, catalogue)).toEqual(["project.view"]);
  expect(togglePermission(["project.view", "issues.run"], "project.view", false, catalogue)).toEqual(["project.view", "issues.run"]);
  expect(withView(["future.perm"], catalogue)).toEqual(["project.view", "future.perm"]);
});

test("D188: the request body trims text and carries the full permission set", () => {
  expect(roleBody({ name: " releaser-less ", description: " no releases ", permissions: ["issues.run"] }, catalogue))
    .toEqual({ name: "releaser-less", description: "no releases", permissions: ["project.view", "issues.run"] });
});

test("D188: a preset or a role in use cannot be deleted, and the reason says so", () => {
  expect(deleteBlocker({ preset: true, members: 0 })).toContain("preset");
  expect(deleteBlocker({ preset: false, members: 1 })).toBe("1 membership holds this role; change them first.");
  expect(deleteBlocker({ preset: false, members: 3 })).toContain("3 memberships");
  expect(deleteBlocker({ preset: false, members: 0 })).toBe("");
  expect(membersText(1)).toBe("1 member");
  expect(membersText(0)).toBe("0 members");
});

test("D188: a role's permissions read as labels in catalogue order", () => {
  expect(permissionLabels(["gates.releases", "project.view"], catalogue)).toEqual(["See the project", "Decide release gates"]);
});

test("D188: create posts, save puts to the role's name, delete deletes", async () => {
  const seen: { url: string; init?: RequestInit }[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => {
    seen.push({ url, init });
    return init?.method === "DELETE" ? new Response(null, { status: 204 }) : new Response(JSON.stringify({ name: "x" }), { status: 200 });
  };
  const body = roleBody({ name: "x", description: "", permissions: [] }, catalogue);
  await createRole(fetchFn, body);
  await saveRole(fetchFn, "a b", body);
  await deleteRole(fetchFn, "a b");
  expect(seen.map((s) => [s.init?.method, s.url])).toEqual([["POST", "/api/roles"], ["PUT", "/api/roles/a%20b"], ["DELETE", "/api/roles/a%20b"]]);
  expect(JSON.parse(String(seen[0]!.init?.body))).toEqual({ name: "x", description: "", permissions: ["project.view"] });
  const refuse = async () => new Response("role is in use", { status: 409 });
  await expect(deleteRole(refuse, "x")).rejects.toThrow("in use");
});
