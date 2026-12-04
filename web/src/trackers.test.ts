import { expect, test } from "bun:test";
import {
  blankTrackerForm, connectBlocker, connectionStatus, deleteOAuthAppConfirmation, deleteTrackerConfirmation, oauthNotice, oauthStartHref,
  projectTrackerChanged, projectTrackerProblem, projectTrackerRequest, registerWebhooksBlocker, requestOf, trackerWebhookStatus, webhookSecretProblem,
  type ProjectTracker, type TrackerConnection,
} from "./trackers";

const conn = (over: Partial<TrackerConnection> = {}): TrackerConnection => ({
  id: "c1", name: "Linear", kind: "linear", auth: "token", credential_hint: "••••1234", authorized: true, needs_reauth: false, project_count: 0,
  oauth_app: false, connector: true, webhook_secret_set: false, webhook_app_managed: false, created_at: "2026-12-04T10:00:00Z", updated_at: "2026-12-04T10:00:00Z", ...over,
});

test("requestOf validates a Linear key and a Jira token as the server does", () => {
  const f = { ...blankTrackerForm(), name: " Linear main ", credential: " lin_key " };
  expect(requestOf(f)).toEqual({ ok: true, request: { name: "Linear main", kind: "linear", auth: "token", credential: "lin_key" } });
  expect(requestOf({ ...f, credential: " " })).toEqual({ ok: false, error: "Paste the API key." });
  expect(requestOf({ ...f, name: "" }).ok).toBe(false);

  const jira = { ...f, kind: "jira" as const, baseURL: "https://fs.atlassian.net", username: "bot@example.com", credential: "tok" };
  expect(requestOf(jira)).toEqual({ ok: true, request: { name: "Linear main", kind: "jira", auth: "token", credential: "tok", base_url: "https://fs.atlassian.net", username: "bot@example.com" } });
  expect(requestOf({ ...jira, baseURL: "" })).toEqual({ ok: false, error: "Enter the Jira site, https://<site>.atlassian.net." });
  expect(requestOf({ ...jira, baseURL: "fs.atlassian.net" }).ok).toBe(false);
  expect(requestOf({ ...jira, username: "" }).ok).toBe(false);
});

test("an OAuth connection needs no credential, and a Jira one may leave the site to the grant", () => {
  const f = { ...blankTrackerForm(), name: "Jira", kind: "jira" as const, auth: "oauth" as const };
  expect(requestOf(f)).toEqual({ ok: true, request: { name: "Jira", kind: "jira", auth: "oauth" } });
  expect(requestOf({ ...f, kind: "linear", credential: "ignored" })).toEqual({ ok: true, request: { name: "Jira", kind: "linear", auth: "oauth" } });
});

test("connectionStatus says what a person must do", () => {
  expect(connectionStatus(conn())).toEqual({ label: "Connected", tone: "ok" });
  expect(connectionStatus(conn({ auth: "oauth", authorized: false }))).toEqual({ label: "Not connected", tone: "warn" });
  expect(connectionStatus(conn({ auth: "oauth", needs_reauth: true }))).toEqual({ label: "Needs authorization", tone: "bad" });
});

test("connectBlocker names the missing piece", () => {
  expect(connectBlocker(conn())).toBe("");
  expect(connectBlocker(conn({ auth: "oauth" }))).toBe("Register the Linear OAuth app first.");
  expect(connectBlocker(conn({ auth: "oauth", oauth_app: true, connector: false }))).toBe("This control plane has no Linear connector yet.");
  expect(connectBlocker(conn({ auth: "oauth", oauth_app: true }))).toBe("");
});

test("trackerWebhookStatus reads the webhook fields", () => {
  expect(trackerWebhookStatus({ webhook_secret_set: false })).toEqual({ label: "Not registered", tone: "neutral" });
  expect(trackerWebhookStatus({ webhook_secret_set: true, webhook_expires_at: "2026-12-30T00:00:00Z" })).toEqual({ label: "Registered", tone: "ok", detail: "Expires 2026-12-30" });
  expect(trackerWebhookStatus({ webhook_secret_set: true, webhook_error: "needs site admin" })).toEqual({ label: "Failed", tone: "bad", detail: "needs site admin" });
  // A Jira OAuth connection signs with the OAuth app's secret: it has no secret of its own, only an expiry.
  expect(trackerWebhookStatus({ webhook_secret_set: false, webhook_expires_at: "2026-12-30T00:00:00Z" }, Date.parse("2026-12-05T00:00:00Z")))
    .toEqual({ label: "Registered", tone: "ok", detail: "Expires 2026-12-30" });
  expect(trackerWebhookStatus({ webhook_secret_set: false, webhook_expires_at: "2026-12-30T00:00:00Z" }, Date.parse("2027-01-02T00:00:00Z")))
    .toEqual({ label: "Expired", tone: "bad", detail: "Expired 2026-12-30; register again" });
});

test("registerWebhooksBlocker says why registering cannot run", () => {
  const ready = conn({ webhook_url: "https://frankie.example/hooks/c1", project_count: 1 });
  expect(registerWebhooksBlocker(ready)).toBe("");
  expect(registerWebhooksBlocker({ ...ready, connector: false })).toContain("no Linear connector");
  expect(registerWebhooksBlocker({ ...ready, webhook_url: undefined })).toContain("webhooks.publicURL");
  expect(registerWebhooksBlocker({ ...ready, auth: "oauth", authorized: false })).toBe("Connect the tracker first.");
  expect(registerWebhooksBlocker({ ...ready, project_count: 0 })).toContain("No project");
});

test("deleting a connection a project names is blocked, as the server refuses it", () => {
  expect(deleteTrackerConfirmation(conn()).blocked).toBe(false);
  const c = deleteTrackerConfirmation(conn({ project_count: 2 }));
  expect(c.blocked).toBe(true);
  expect(c.lines.join(" ")).toContain("2 projects use it");
});

test("removing an OAuth app names the connections that lose their refresh", () => {
  const lines = deleteOAuthAppConfirmation("linear", [conn({ auth: "oauth", name: "L1" }), conn({ auth: "token", name: "L2" }), conn({ kind: "jira", auth: "oauth", name: "J" })]).lines;
  expect(lines.join(" ")).toContain("Connected now: L1.");
});

test("oauthNotice reads the round trip's search", () => {
  expect(oauthNotice({}, [])).toBeUndefined();
  expect(oauthNotice({ error: "denied" }, [])).toEqual({ tone: "bad", text: "The authorization was declined at the tracker." });
  expect(oauthNotice({ error: "weird" }, [])?.tone).toBe("bad");
  expect(oauthNotice({ connected: "c1" }, [conn({ acts_as: "Frankie" })])).toEqual({ tone: "ok", text: "Connected Linear as Frankie." });
  expect(oauthStartHref("a b")).toBe("/api/trackers/a%20b/oauth/start");
});

const pt = (over: Partial<ProjectTracker> = {}): ProjectTracker => ({ connection_id: null, scope: "", filter: "", issue_count: 0, ...over });

test("a project's tracker form saves what changed and says what cannot change with issues", () => {
  const host = { connection: "", scope: "", filter: "" };
  expect(projectTrackerChanged(pt(), host)).toBe(false);
  expect(projectTrackerChanged(pt(), { ...host, connection: "c1", scope: "FL" })).toBe(true);
  expect(projectTrackerProblem(pt(), { ...host, connection: "c1" })).toBe("Pick the scope to take issues from.");
  expect(projectTrackerProblem(pt(), { ...host, connection: "c1", scope: "FL" })).toBe("");
  expect(projectTrackerProblem(pt({ issue_count: 3 }), { ...host, connection: "c1", scope: "FL" })).toContain("already has issues");

  const onLinear = pt({ connection_id: "c1", scope: "FL", filter: "{}", issue_count: 3 });
  expect(projectTrackerProblem(onLinear, { connection: "c1", scope: "FL", filter: '{"a":1}' })).toBe("");
  expect(projectTrackerProblem(onLinear, { connection: "c1", scope: "OPS", filter: "{}" })).toContain("already has issues");
  expect(projectTrackerProblem(onLinear, host)).toContain("already has issues");

  expect(projectTrackerRequest(host)).toEqual({ connection_id: null, scope: "", filter: "" });
  expect(projectTrackerRequest({ connection: "c1", scope: "FL", filter: " {} " })).toEqual({ connection_id: "c1", scope: "FL", filter: "{}" });
});

test("an app-managed webhook says it is set in Linear, whether or not the secret is saved", () => {
  const managed = { webhook_app_managed: true, webhook_secret_set: false };
  expect(trackerWebhookStatus(managed)).toMatchObject({ label: "Set up in Linear", tone: "warn" });
  expect(trackerWebhookStatus({ ...managed, webhook_secret_set: true })).toMatchObject({ label: "Set in Linear", tone: "ok" });
  // Never a registered or failed label: Frankie registers nothing for it.
  expect(trackerWebhookStatus({ ...managed, webhook_error: "left over" }).label).toBe("Set up in Linear");
  expect(registerWebhooksBlocker(conn({ auth: "oauth", webhook_app_managed: true, webhook_url: "https://f.example/hooks/c1" }))).toContain("OAuth app's settings in Linear");
});

test("webhookSecretProblem refuses what the server refuses", () => {
  expect(webhookSecretProblem("lin_wh_abc")).toBe("");
  expect(webhookSecretProblem("  lin_wh_abc ")).toBe("");
  expect(webhookSecretProblem("   ")).not.toBe("");
  expect(webhookSecretProblem("two words")).not.toBe("");
  expect(webhookSecretProblem("a".repeat(501))).not.toBe("");
});
