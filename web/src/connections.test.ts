import { expect, test } from "bun:test";
import { authTypeLabel, defaultBaseURL, lastDeliveryLabel, providerLabel, registeredHook, suggestKeyPrefix, webhookFailures, webhookState } from "./connections";

test("provider labels and defaults cover GitHub, GitLab and Bitbucket", () => {
  expect(providerLabel("github")).toBe("GitHub");
  expect(providerLabel("gitlab")).toBe("GitLab");
  expect(providerLabel("bitbucket")).toBe("Bitbucket");
  expect(authTypeLabel("github_app")).toBe("GitHub App");
  expect(authTypeLabel("token")).toBe("Token");
  expect(defaultBaseURL("github")).toBe("https://github.com");
  expect(defaultBaseURL("gitlab")).toBe("https://gitlab.com");
  expect(defaultBaseURL("bitbucket")).toBe("https://bitbucket.org");
});

test("suggestKeyPrefix derives valid lowercase prefixes from repo paths", () => {
  expect(suggestKeyPrefix("misarescu/Goodreads-Clone")).toBe("gc");
  expect(suggestKeyPrefix("group/sub/payments-service")).toBe("ps");
  expect(suggestKeyPrefix("acme/frankie")).toBe("fran");
  expect(suggestKeyPrefix("acme/42app")).toBe("p42ap");
  expect(suggestKeyPrefix("")).toBe("");
});

const hook = { webhook_supported: true, webhook_secret_set: true, webhook_url: "https://h.example/hooks/x", webhook_automatic: true, auth_type: "token" } as const;

test("webhookState says what a deployer needs to know about a connection", () => {
  expect(webhookState({ ...hook, webhook_supported: false })).toEqual({ label: "Not supported", tone: "neutral" });
  expect(webhookState({ ...hook, auth_type: "github_app", webhook_automatic: false, webhook_secret_set: false }).label).toBe("Set in the GitHub App");
  expect(webhookState({ ...hook, webhook_url: undefined, webhook_automatic: false, webhook_secret_set: false })).toEqual({ label: "No public URL", tone: "warn" });
  expect(webhookState({ ...hook, webhook_url: undefined, webhook_automatic: false }).label).toBe("Secret set, no public URL");
  expect(webhookState({ ...hook, webhook_secret_set: false })).toEqual({ label: "Pending", tone: "warn" });
  expect(webhookState({ ...hook, webhook_automatic: false, webhook_secret_set: false })).toEqual({ label: "Manual", tone: "neutral" });
});

const now = new Date("2026-12-01T12:00:00Z");

test("webhookState says whether deliveries arrive for a connection with a secret", () => {
  const recent = "2026-12-01T11:57:00Z";
  expect(webhookState({ ...hook, webhook_last_delivery_at: recent }, now))
    .toEqual({ label: "Receiving · 3 min ago", tone: "ok", detail: "Registered by Frankie" });
  expect(webhookState(hook, now)).toEqual({ label: "No deliveries in 7 days", tone: "warn", detail: "Registered by Frankie" });
  const app = { ...hook, auth_type: "github_app", webhook_automatic: false } as const;
  expect(webhookState({ ...app, webhook_last_delivery_at: recent }, now))
    .toEqual({ label: "Receiving · 3 min ago", tone: "ok", detail: "Set in the GitHub App" });
  expect(webhookState(app, now)).toEqual({ label: "No deliveries in 7 days", tone: "warn", detail: "Set in the GitHub App" });
  expect(webhookState({ ...hook, webhook_automatic: false }, now).detail).toBeUndefined();
});

test("webhookState trusts a delivery that arrived over a missing public URL", () => {
  const got = webhookState({ ...hook, webhook_url: undefined, webhook_automatic: false, webhook_last_delivery_at: "2026-12-01T11:57:00Z" }, now);
  expect(got.tone).toBe("ok");
  expect(got.label).toBe("Receiving · 3 min ago");
});

test("lastDeliveryLabel names the event, not a heartbeat", () => {
  expect(lastDeliveryLabel("2026-12-01T11:55:00Z", now)).toBe("Last event 5 min ago");
});

test("webhookFailures counts the repositories that failed", () => {
  const r = (status: "registered" | "error") => ({ repository_id: "r", full_name: "a/b", status });
  expect(webhookFailures({ repositories: [r("registered"), r("error"), r("error")] })).toBe(2);
  expect(webhookFailures({ repositories: [] })).toBe(0);
});

test("a registered hook shows only while the repository is on a token connection", () => {
  const hook = { status: "registered" as const, hook_id: "1", checked_at: "2026-11-29T15:36:16Z" };
  const conns = [{ id: "pat", auth_type: "token" as const }, { id: "app", auth_type: "github_app" as const }];
  expect(registeredHook({ connection_id: "pat", webhook: hook }, conns)).toEqual(hook);
  expect(registeredHook({ connection_id: "app", webhook: hook }, conns)).toBeUndefined();
  expect(registeredHook({ connection_id: "gone", webhook: hook }, conns)).toBeUndefined();
});

import { confirmationMatches, deleteConnectionConfirmation, findRegistered, deleteRepositoryConfirmation, rotateSecretConfirmation, settingsChangeLabel, settingsChangeParts, shortDay } from "./connections";
import type { GitConnection, Repository, RepositoryProject } from "./connections";

const repo = (over: Partial<Repository> = {}) => ({
  id: "r1", connection_id: "c1", connection_name: "main", provider: "gitlab", full_name: "mischu-group/mischu-project",
  clone_url: "", base_branch: "main", projects: [project()], capabilities: {}, created_at: "", updated_at: "", ...over,
}) as unknown as Repository;

const project = (over: Partial<RepositoryProject> = {}): RepositoryProject => ({
  id: "p1", name: "Mischu", key_prefix: "mp", primary: true, issue_count: 3, release_count: 1, repository_count: 1, ...over,
});

test("deleting a repository names it, its project and the issue count, and asks to type its name when issues exist (D181)", () => {
  const c = deleteRepositoryConfirmation(repo());
  const text = c.lines.join(" ");
  expect(text).toContain("mischu-group/mischu-project");
  expect(text).toContain("Mischu (MP) has 3 issues and 1 release");
  expect(text).toContain("The project is kept");
  expect(c.typeToConfirm).toBe("mischu-group/mischu-project");
  expect(c.blocked).toBe(false);
});

test("the last repository of an empty project says the project goes with it and needs no typing", () => {
  const c = deleteRepositoryConfirmation(repo({ projects: [project({ issue_count: 0, release_count: 0 })] }));
  expect(c.lines.join(" ")).toContain("the project Mischu (MP) is deleted too");
  expect(c.typeToConfirm).toBeNull();
});

test("a primary repository with siblings is refused before the click (D172)", () => {
  const c = deleteRepositoryConfirmation(repo({ projects: [project({ repository_count: 3 })] }));
  expect(c.blocked).toBe(true);
  expect(c.lines.join(" ")).toContain("which has 2 other repositories");
});

test("a non-primary repository says the project keeps the others", () => {
  const c = deleteRepositoryConfirmation(repo({ projects: [project({ primary: false, repository_count: 2 })] }));
  expect(c.blocked).toBe(false);
  expect(c.lines.join(" ")).toContain("keeps its other 1 repository");
});

test("D190: a repository in several projects names each, is refused when it is the primary of one with others, and asks to type its name when any has issues", () => {
  const shared = repo({ projects: [
    project({ id: "p1", name: "Api", key_prefix: "api", primary: false, issue_count: 0, release_count: 0, repository_count: 2 }),
    project({ id: "p2", name: "Mobile", key_prefix: "mob", primary: false, issue_count: 4, release_count: 0, repository_count: 3 }),
  ] });
  const c = deleteRepositoryConfirmation(shared);
  const text = c.lines.join(" ");
  expect(text).toContain("linked to 2 projects, and is unlinked from each: Api (API), Mobile (MOB)");
  expect(text).toContain("Project Api (API) has 0 issues and 0 releases");
  expect(text).toContain("Project Mobile (MOB) has 4 issues and 0 releases");
  expect(c.blocked).toBe(false);
  expect(c.typeToConfirm).toBe("mischu-group/mischu-project");

  const primary = deleteRepositoryConfirmation(repo({ projects: [project({ id: "p1", primary: false }), project({ id: "p2", name: "Mobile", key_prefix: "mob", primary: true, repository_count: 2 })] }));
  expect(primary.blocked).toBe(true);
  expect(primary.lines.join(" ")).toContain("primary repository of Mobile (MOB), which has 1 other repository");
  expect(primary.typeToConfirm).toBeNull();

  const free = deleteRepositoryConfirmation(repo({ projects: [] }));
  expect(free.lines.join(" ")).toContain("not linked to a project");
});

test("D190: adding a path that is registered already finds it, whatever its case", () => {
  const all = [{ full_name: "acme/Proto", id: "r1" }, { full_name: "acme/api", id: "r2" }];
  expect(findRegistered(all, " ACME/proto ")?.id).toBe("r1");
  expect(findRegistered(all, "acme/none")).toBeUndefined();
  expect(findRegistered(all, "  ")).toBeUndefined();
});

test("a connection with repositories cannot be deleted; rotating warns the old secret stops", () => {
  const conn = { id: "c", name: "gl", provider: "gitlab", repository_count: 2, webhook_automatic: true } as unknown as GitConnection;
  expect(deleteConnectionConfirmation(conn).blocked).toBe(true);
  expect(deleteConnectionConfirmation({ ...conn, repository_count: 0 }).blocked).toBe(false);
  expect(rotateSecretConfirmation(conn).lines[0]).toContain("stops working immediately");
});

test("typing must match the full name exactly, ignoring surrounding space", () => {
  expect(confirmationMatches("a/b", " a/b ")).toBe(true);
  expect(confirmationMatches("a/b", "a/B")).toBe(false);
  expect(confirmationMatches(null, "")).toBe(true);
});

test("a change reads as who did what to what", () => {
  expect(settingsChangeLabel({ id: "1", kind: "repository.deleted", subject: "a/b", actor: "mihai", detail: {}, created_at: "" })).toBe("mihai deleted repository a/b");
  expect(settingsChangeParts({ id: "1", kind: "connection.created", subject: "GitLab", actor: "admin", detail: {}, created_at: "" })).toEqual({ who: "admin", what: "added connection GitLab" });
  expect(shortDay("2026-11-29T12:00:00Z", "en-US", "UTC")).toBe("Nov 29");
});

test("a change of a kind the list has no phrase for reads in words, not as its key", () => {
  const c = (kind: string) => settingsChangeParts({ id: "1", kind, subject: "x", actor: "admin", detail: {}, created_at: "" }).what;
  expect(c("role.created")).toBe("created role x");
  expect(c("driver_credential.updated")).toBe("edited driver credential x");
  expect(c("reset")).toBe("reset x");
});
