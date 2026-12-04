// Issue tracker connections managed in Settings > Trackers (M19, D213, D232,
// D237), and a project's tracker choice: Jira Cloud and Linear, with an API
// token or OAuth. Secrets are write-only: the API returns a hint of the end.

import type { Confirmation, GitProviderKind } from "@/connections";

export type TrackerKind = "jira" | "linear";
export type TrackerAuth = "token" | "oauth";

export const trackerKinds: TrackerKind[] = ["jira", "linear"];

export type TrackerConnection = {
  id: string;
  name: string;
  kind: TrackerKind;
  auth: TrackerAuth;
  /** The Jira site; absent on Linear. */
  base_url?: string;
  /** The Jira account email of an API token. */
  username?: string;
  credential_hint: string;
  /** A credential is stored; false for an OAuth connection nobody connected yet. */
  authorized: boolean;
  /** Who the credential acts as, as the last test or connect said. */
  acts_as?: string;
  needs_reauth: boolean;
  project_count: number;
  /** The kind has an OAuth app registered, so Connect works. */
  oauth_app: boolean;
  /** The control plane has a connector for the kind. */
  connector: boolean;
  webhook_secret_set: boolean;
  /**
   * The webhook is set on the tracker's OAuth app by an administrator, not
   * registered by Frankie (Linear with OAuth, D241): the page shows the URL and
   * keeps the signing secret.
   */
  webhook_app_managed: boolean;
  webhook_expires_at?: string;
  webhook_error?: string;
  /** Where the tracker delivers; absent until webhooks.publicURL is set. */
  webhook_url?: string;
  /** When a delivery that reported something Frankie uses was last accepted (7 days kept). */
  webhook_last_delivery_at?: string;
  created_by?: string;
  created_at: string;
  updated_at: string;
};

export type TrackerOAuthApp = {
  kind: TrackerKind;
  registered: boolean;
  client_id?: string;
  /** What the app's redirect URL must be set to at the tracker. */
  callback_url: string;
  updated_by?: string;
  updated_at?: string;
};

export type TrackerScope = { key: string; name: string };

export type TrackerTestResult = { ok: boolean; summary: string; error: string };

/** A project's tracker; a null connection is its primary repository's git host. */
export type ProjectTracker = {
  connection_id: string | null;
  connection_name?: string;
  kind?: TrackerKind;
  scope: string;
  filter: string;
  host_provider?: GitProviderKind;
  issue_count: number;
};

export type TrackerRequest = {
  name: string;
  kind: TrackerKind;
  auth: TrackerAuth;
  base_url?: string;
  username?: string;
  credential?: string;
};

export type TrackerForm = { name: string; kind: TrackerKind; auth: TrackerAuth; baseURL: string; username: string; credential: string };

export type RequestResult = { ok: true; request: TrackerRequest } | { ok: false; error: string };

export const kindLabel = (k: TrackerKind): string => (k === "jira" ? "Jira" : "Linear");
export const authLabel = (a: TrackerAuth): string => (a === "oauth" ? "OAuth" : "API token");

export function blankTrackerForm(): TrackerForm {
  return { name: "", kind: "linear", auth: "token", baseURL: "", username: "", credential: "" };
}

/** What each field of a connection is called for a kind and auth. */
export function credentialLabel(kind: TrackerKind): string {
  return kind === "jira" ? "API token" : "API key";
}

/** The request a form makes, or what is wrong with it; the server checks the same. */
export function requestOf(f: TrackerForm): RequestResult {
  const name = f.name.trim();
  if (!name) return { ok: false, error: "Give the connection a name." };
  const req: TrackerRequest = { name, kind: f.kind, auth: f.auth };
  if (f.kind === "jira") {
    const site = f.baseURL.trim();
    if (f.auth === "token") {
      if (!site) return { ok: false, error: "Enter the Jira site, https://<site>.atlassian.net." };
      if (!f.username.trim()) return { ok: false, error: "Enter the email of the Jira account the API token belongs to." };
    }
    if (site) {
      if (!/^https?:\/\/[^/\s]+/i.test(site)) return { ok: false, error: "The Jira site must be an http(s) URL." };
      req.base_url = site;
    }
    if (f.auth === "token") req.username = f.username.trim();
  }
  if (f.auth === "token") {
    if (!f.credential.trim()) return { ok: false, error: `Paste the ${credentialLabel(f.kind)}.` };
    req.credential = f.credential.trim();
  }
  return { ok: true, request: req };
}

export type StatusLabel = { label: string; tone: "ok" | "warn" | "bad" | "neutral" };

/** The connection's state at a glance. */
export function connectionStatus(c: TrackerConnection): StatusLabel {
  if (c.needs_reauth) return { label: "Needs authorization", tone: "bad" };
  if (c.auth === "oauth" && !c.authorized) return { label: "Not connected", tone: "warn" };
  return { label: "Connected", tone: "ok" };
}

/** What registering a connection's webhooks did, per scope (a Jira project or Linear team). */
export type TrackerWebhookResult = {
  delivery_url: string;
  scopes: { scope: string; status: "registered" | "error" | "app_managed"; expires_at?: string; message?: string }[];
};

/**
 * The webhook state of a connection: what the control plane registered or last
 * failed at. Polling continues either way (D238), so a failure or an expiry
 * costs latency only; the detail says so.
 */
export function trackerWebhookStatus(
  c: Pick<TrackerConnection, "webhook_secret_set" | "webhook_error" | "webhook_expires_at"> & { webhook_app_managed?: boolean },
  now: number = Date.now(),
): StatusLabel & { detail?: string } {
  if (c.webhook_app_managed) {
    return c.webhook_secret_set
      ? { label: "Set in Linear", tone: "ok", detail: "Signing secret saved; the webhook is set in the OAuth app's settings in Linear" }
      : { label: "Set up in Linear", tone: "warn", detail: "Set the webhook URL in the OAuth app's settings in Linear, then save its signing secret here" };
  }
  if (c.webhook_error) return { label: "Failed", tone: "bad", detail: c.webhook_error };
  if (c.webhook_expires_at) {
    const day = c.webhook_expires_at.slice(0, 10);
    if (Date.parse(c.webhook_expires_at) <= now) return { label: "Expired", tone: "bad", detail: `Expired ${day}; register again` };
    return { label: "Registered", tone: "ok", detail: `Expires ${day}` };
  }
  if (c.webhook_secret_set) return { label: "Registered", tone: "ok" };
  return { label: "Not registered", tone: "neutral" };
}

/** Why Register webhooks cannot run for a connection, or empty. */
export function registerWebhooksBlocker(c: TrackerConnection): string {
  if (c.webhook_app_managed) return "This connection's webhook is set in the OAuth app's settings in Linear, not registered by Frankie.";
  if (!c.connector) return `This control plane has no ${kindLabel(c.kind)} connector yet.`;
  if (!c.webhook_url) return "Set webhooks.publicURL to register webhooks.";
  if (c.auth === "oauth" && !c.authorized) return "Connect the tracker first.";
  if (c.project_count === 0) return "No project uses this connection yet.";
  return "";
}

/** Why a pasted signing secret cannot be saved, or empty; the server checks the same. */
export function webhookSecretProblem(secret: string): string {
  const v = secret.trim();
  if (!v) return "Paste the signing secret Linear shows for the webhook.";
  if (/\s/.test(v)) return "A signing secret has no spaces.";
  if (v.length > 500) return "That is too long to be a signing secret.";
  return "";
}

/** The sentence under the Connect button: why it cannot be used, or empty. */
export function connectBlocker(c: TrackerConnection): string {
  if (c.auth !== "oauth") return "";
  if (!c.oauth_app) return `Register the ${kindLabel(c.kind)} OAuth app first.`;
  if (!c.connector) return `This control plane has no ${kindLabel(c.kind)} connector yet.`;
  return "";
}

/** The dialog for deleting a connection. The server refuses one a project names. */
export function deleteTrackerConfirmation(c: TrackerConnection): Confirmation {
  return {
    title: `Delete tracker connection ${c.name}?`,
    lines: [
      `Removes the ${kindLabel(c.kind)} connection ${c.name} and its stored credential${c.auth === "oauth" ? " and tokens" : ""}. The credential cannot be recovered; ${c.auth === "oauth" ? "connect again" : "paste it again"} to restore the connection.`,
      c.project_count > 0
        ? `${c.project_count === 1 ? "1 project uses" : `${c.project_count} projects use`} it: move ${c.project_count === 1 ? "it" : "them"} to another tracker first. The server refuses this deletion.`
        : "No project uses it.",
    ],
    blocked: c.project_count > 0,
    typeToConfirm: null,
    confirmLabel: "Delete connection",
  };
}

/** The dialog for removing an OAuth app: connections that use it can no longer connect or refresh. */
export function deleteOAuthAppConfirmation(kind: TrackerKind, connections: TrackerConnection[]): Confirmation {
  const affected = connections.filter((c) => c.kind === kind && c.auth === "oauth" && c.authorized);
  return {
    title: `Remove the ${kindLabel(kind)} OAuth app?`,
    lines: [
      `Removes the client ID and secret. ${kindLabel(kind)} connections that use OAuth can no longer connect or refresh their tokens until an app is registered again.`,
      affected.length > 0 ? `Connected now: ${affected.map((c) => c.name).join(", ")}.` : "No OAuth connection of this kind is connected.",
    ],
    blocked: false,
    typeToConfirm: null,
    confirmLabel: "Remove app",
  };
}

const oauthErrors: Record<string, string> = {
  no_oauth_app: "Register the OAuth app for this kind first.",
  not_oauth: "That connection does not use OAuth.",
  not_found: "That connection no longer exists.",
  no_connector: "This control plane has no connector for that tracker kind yet.",
  not_configured: "The control plane has no credentials encryption key, so it cannot keep tracker connections.",
  start_failed: "Could not start the authorization. Try again.",
  invalid_state: "The authorization expired or was started by someone else. Press Connect again.",
  missing_code: "The tracker returned without an authorization code.",
  denied: "The authorization was declined at the tracker.",
  exchange_failed: "The tracker did not accept the authorization. Check the OAuth app's client ID, secret and redirect URL, then try again.",
  forbidden: "Only an administrator can connect a tracker.",
};

/** What the OAuth round trip says, from the page's ?connected and ?error. */
export function oauthNotice(search: { connected?: string; error?: string }, connections: TrackerConnection[]): { tone: "ok" | "bad"; text: string } | undefined {
  if (search.error) return { tone: "bad", text: oauthErrors[search.error] ?? "The authorization failed." };
  if (search.connected) {
    const c = connections.find((x) => x.id === search.connected);
    return { tone: "ok", text: c ? `Connected ${c.name}${c.acts_as ? ` as ${c.acts_as}` : ""}.` : "Connected." };
  }
  return undefined;
}

/** The path that starts an OAuth authorization: a full-page navigation, the API redirects to the consent page. */
export const oauthStartHref = (id: string): string => `/api/trackers/${encodeURIComponent(id)}/oauth/start`;

// ---- A project's tracker ----

/** The select's value for the primary repository's git host. */
export const HOST_CHOICE = "";

export const filterLabel = (kind: TrackerKind | undefined): string => (kind === "jira" ? "JQL filter" : "IssueFilter (JSON)");

export function filterHint(kind: TrackerKind | undefined): string {
  return kind === "jira"
    ? "Optional JQL clause, replacing the intake label: project = ABC AND labels = frankie."
    : "Optional Linear IssueFilter as JSON, replacing the intake label: {\"labels\": {\"name\": {\"eq\": \"frankie\"}}}.";
}

export const scopeLabel = (kind: TrackerKind | undefined): string => (kind === "jira" ? "Jira project" : "Linear team");

export type ProjectTrackerForm = { connection: string; scope: string; filter: string };

export function projectTrackerForm(t: ProjectTracker): ProjectTrackerForm {
  return { connection: t.connection_id ?? HOST_CHOICE, scope: t.scope, filter: t.filter };
}

/** Whether the form differs from what is saved. */
export function projectTrackerChanged(t: ProjectTracker, f: ProjectTrackerForm): boolean {
  const saved = projectTrackerForm(t);
  return saved.connection !== f.connection || saved.scope !== f.scope || saved.filter !== f.filter;
}

/** Why the form cannot be saved, or empty. A project with issues can change its filter and nothing else (D231). */
export function projectTrackerProblem(t: ProjectTracker, f: ProjectTrackerForm): string {
  if (f.connection !== HOST_CHOICE && !f.scope) return "Pick the scope to take issues from.";
  const saved = projectTrackerForm(t);
  const movesTracker = saved.connection !== f.connection || (f.connection !== HOST_CHOICE && saved.scope !== f.scope);
  if (movesTracker && t.issue_count > 0) {
    return "The project already has issues, and Jira and Linear issues keep the tracker's numbers as their keys: it can change its filter, not its tracker or scope.";
  }
  return "";
}

/** The request body for PUT /api/projects/{project}/tracker. */
export function projectTrackerRequest(f: ProjectTrackerForm): { connection_id: string | null; scope: string; filter: string } {
  return f.connection === HOST_CHOICE
    ? { connection_id: null, scope: "", filter: "" }
    : { connection_id: f.connection, scope: f.scope, filter: f.filter.trim() };
}
