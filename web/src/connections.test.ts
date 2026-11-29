import { expect, test } from "bun:test";
import { authTypeLabel, defaultBaseURL, providerLabel, suggestKeyPrefix, webhookFailures, webhookState } from "./connections";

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
  expect(webhookState({ ...hook, auth_type: "github_app", webhook_automatic: false }).label).toBe("Set in the GitHub App");
  expect(webhookState({ ...hook, webhook_url: undefined, webhook_automatic: false, webhook_secret_set: false })).toEqual({ label: "No public URL", tone: "warn" });
  expect(webhookState({ ...hook, webhook_url: undefined, webhook_automatic: false }).label).toBe("Secret set, no public URL");
  expect(webhookState(hook)).toEqual({ label: "Automatic", tone: "ok" });
  expect(webhookState({ ...hook, webhook_secret_set: false })).toEqual({ label: "Pending", tone: "warn" });
});

test("webhookFailures counts the repositories that failed", () => {
  const r = (status: "registered" | "error") => ({ repository_id: "r", full_name: "a/b", status });
  expect(webhookFailures({ repositories: [r("registered"), r("error"), r("error")] })).toBe(2);
  expect(webhookFailures({ repositories: [] })).toBe(0);
});
