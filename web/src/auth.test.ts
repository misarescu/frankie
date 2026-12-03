import { describe, expect, test } from "bun:test";
import { accessSummary, accessText, can, canAnywhere, displayUserName, inviteProjectKey, issueProject, safeNextPath, ssoErrorMessage, withSession } from "./auth";

describe("auth helpers (M10)", () => {
  test("D187, D188: a person holds a permission in a project through their role there", () => {
    const dan = { admin: false, projects: { gc: { role: "member", permissions: ["project.view", "issues.run"] } } };
    expect(can(dan, "gc", "issues.run")).toBe(true);
    expect(can(dan, "gc", "gates.releases")).toBe(false);
    expect(can(dan, "dum", "project.view")).toBe(false);
    expect(can(dan, undefined, "issues.run")).toBe(false);
    expect(can(undefined, "gc", "project.view")).toBe(false);
    expect(can({ admin: true, projects: {} }, "dum", "gates.releases")).toBe(true);
  });

  test("D188: a permission held in any project counts where the project is not known", () => {
    const dan = { admin: false, projects: { gc: { role: "member", permissions: ["project.view", "gates.releases"] } } };
    expect(canAnywhere(dan, "gates.releases")).toBe(true);
    expect(canAnywhere(dan, "members.manage")).toBe(false);
    expect(canAnywhere({ admin: true, projects: {} }, "members.manage")).toBe(true);
    expect(canAnywhere(null, "project.view")).toBe(false);
  });

  test("an issue key names its project, an invite row its key, and access reads as text", () => {
    expect(issueProject("frk-42")).toBe("frk");
    expect(issueProject(undefined)).toBeUndefined();
    expect(inviteProjectKey({ project: "gc", role: "member" })).toBe("gc");
    expect(inviteProjectKey({ prefix: "dum", role: "viewer" })).toBe("dum");
    expect(accessText(false, { gc: "member", dum: "viewer" })).toBe("dum: viewer, gc: member");
    expect(accessText(true, {})).toBe("administrator");
    expect(accessText(false, {})).toBe("no projects");
  });

  test("displayUserName prefers display_name over username", () => {
    expect(displayUserName({ display_name: "Mihai", username: "mihai" })).toBe("Mihai");
    expect(displayUserName({ display_name: "  ", username: "mihai" })).toBe("mihai");
  });

  test("safeNextPath rejects open redirects and auth loops", () => {
    expect(safeNextPath(undefined)).toBe("/");
    expect(safeNextPath("/projects/frk/board?view=graph")).toBe("/projects/frk/board?view=graph");
    expect(safeNextPath("https://evil.example")).toBe("/");
    expect(safeNextPath("//evil.example")).toBe("/");
    expect(safeNextPath("/login")).toBe("/");
    expect(safeNextPath("/login?next=/")).toBe("/");
    expect(safeNextPath("/invite/abc")).toBe("/");
  });

  test("ssoErrorMessage maps known codes", () => {
    expect(ssoErrorMessage(undefined)).toBeNull();
    expect(ssoErrorMessage("not_allowed")).toContain("allowlist");
    expect(ssoErrorMessage("identity_in_use")).toContain("already linked");
    expect(ssoErrorMessage("provider_unavailable")).toContain("not enabled");
    expect(ssoErrorMessage("unknown_code")).toContain("Sign-in failed");
  });

  test("withSession sends same-origin credentials and notifies on 401", async () => {
    let seenCreds: RequestCredentials | undefined;
    let unauthCount = 0;
    const f = withSession(async (_url, init) => {
      seenCreds = init?.credentials;
      return new Response("unauthorized", { status: 401 });
    }, () => { unauthCount++; });

    await expect(f("/api/issues/start", { method: "POST" })).rejects.toThrow(/session has expired/i);
    expect(seenCreds).toBe("same-origin");
    expect(unauthCount).toBe(1);
  });
});

describe("accessSummary (D187)", () => {
  test("says the one project's role, or how many projects", () => {
    expect(accessSummary({})).toBe("No projects");
    expect(accessSummary({ gc: { role: "member", permissions: [] } })).toBe("member of gc");
    expect(accessSummary({ gc: { role: "member", permissions: [] }, dum: { role: "viewer", permissions: [] } })).toBe("2 projects");
  });
});
