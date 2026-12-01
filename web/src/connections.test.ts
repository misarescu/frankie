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
