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

import { confirmationMatches, deleteConnectionConfirmation, deleteRepositoryConfirmation, rotateSecretConfirmation, settingsChangeLabel } from "./connections";
import type { GitConnection, Repository } from "./connections";

const repo = (over: Partial<Repository> = {}) => ({
  id: "r1", connection_id: "c1", connection_name: "main", provider: "gitlab", full_name: "mischu-group/mischu-project",
  clone_url: "", base_branch: "main", project_id: "p1", project_name: "Mischu", project_key_prefix: "mp", project_primary: true,
  project_issue_count: 3, project_release_count: 1, project_repository_count: 1, capabilities: {}, created_at: "", updated_at: "", ...over,
}) as unknown as Repository;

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
  const c = deleteRepositoryConfirmation(repo({ project_issue_count: 0, project_release_count: 0 }));
  expect(c.lines.join(" ")).toContain("the project Mischu (MP) is deleted too");
  expect(c.typeToConfirm).toBeNull();
});

test("a primary repository with siblings is refused before the click (D172)", () => {
  const c = deleteRepositoryConfirmation(repo({ project_repository_count: 3 }));
  expect(c.blocked).toBe(true);
  expect(c.lines.join(" ")).toContain("which has 2 other repositories");
});

test("a non-primary repository says the project keeps the others", () => {
  const c = deleteRepositoryConfirmation(repo({ project_primary: false, project_repository_count: 2 }));
  expect(c.blocked).toBe(false);
  expect(c.lines.join(" ")).toContain("keeps its other 1 repository");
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
});
