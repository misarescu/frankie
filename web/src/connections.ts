// Git host connections and repositories managed in Settings > Git connections (M11).

import { ago } from "./format";

export type GitProviderKind = "github" | "gitlab" | "bitbucket";
export type ConnectionAuthType = "token" | "github_app";

export type ProviderCapabilities = {
  sub_issues: boolean;
  issue_dependencies: boolean;
  releases: boolean;
  provider_checks: boolean;
  merge_methods: string[];
  notes?: string[];
};

export type GitConnection = {
  id: string;
  name: string;
  provider: GitProviderKind;
  auth_type: ConnectionAuthType;
  base_url: string;
  api_url?: string;
  app_id?: number;
  installation_id?: number;
  username?: string;
  credential_hint: string;
  repository_count: number;
  capabilities: ProviderCapabilities;
  created_by?: string;
  created_at: string;
  updated_at: string;
  /** Whether the webhook receiver takes this connection's deliveries (GitHub and GitLab). */
  webhook_supported: boolean;
  webhook_secret_set: boolean;
  /** Where the provider delivers; absent until webhooks.publicURL is set. */
  webhook_url?: string;
  /** Frankie registers the hooks itself, on start and hourly. */
  webhook_automatic: boolean;
  /**
   * When the receiver last accepted a delivery that reported something Frankie
   * uses (a ping or an ignored event is not recorded). Absent: none in the 7
   * days the receiver keeps them.
   */
  webhook_last_delivery_at?: string;
};

export type Repository = {
  id: string;
  connection_id: string;
  connection_name: string;
  provider: GitProviderKind;
  full_name: string;
  clone_url: string;
  base_branch: string;
  project_id?: string;
  project_name?: string;
  project_key_prefix?: string;
  /** Whether it is its project's primary repository (D172). */
  project_primary?: boolean;
  /** What deleting it touches: its project issues, releases and repositories. */
  project_issue_count?: number;
  project_release_count?: number;
  project_repository_count?: number;
  capabilities: ProviderCapabilities;
  warnings?: string[];
  /** The last result of registering this repository's webhook; absent if none was tried. */
  webhook?: RepositoryWebhook;
  /** The same for this repository, from deliveries recorded since this was added. */
  webhook_last_delivery_at?: string;
  created_at: string;
  updated_at: string;
};

export type RemoteRepository = {
  full_name: string;
  clone_url: string;
  default_branch: string;
  private: boolean;
  description?: string;
};

export type ConnectionTestResult = {
  ok: boolean;
  summary?: string;
  error?: string;
  capabilities: ProviderCapabilities;
};

export function providerLabel(p: GitProviderKind): string {
  switch (p) {
    case "github": return "GitHub";
    case "gitlab": return "GitLab";
    case "bitbucket": return "Bitbucket";
  }
}

export function authTypeLabel(a: ConnectionAuthType): string {
  return a === "github_app" ? "GitHub App" : "Token";
}

export function defaultBaseURL(p: GitProviderKind): string {
  switch (p) {
    case "github": return "https://github.com";
    case "gitlab": return "https://gitlab.com";
    case "bitbucket": return "https://bitbucket.org";
  }
}

// suggestKeyPrefix proposes a short lowercase issue key prefix from a
// repository's name (e.g. "misarescu/Goodreads-Clone" -> "gc", "acme/api" -> "api").
export function suggestKeyPrefix(fullName: string): string {
  const leaf = fullName.trim().split("/").pop() ?? "";
  const words = leaf.toLowerCase().split(/[^a-z0-9]+/).filter(Boolean);
  if (words.length === 0) return "";
  let candidate = words.length > 1
    ? words.map((w) => w[0]).join("")
    : words[0]!.slice(0, 4);
  if (!/^[a-z]/.test(candidate)) candidate = `p${candidate}`;
  return candidate.replace(/[^a-z0-9_-]/g, "").slice(0, 12);
}

// ---- Provider webhooks (M12, D152, D155) ----

/** The last result of registering a repository's webhook on its provider. */
export type RepositoryWebhook = {
  status: "registered" | "error";
  hook_id?: string;
  message?: string;
  checked_at: string;
};

/** One repository's result in a register or rotate answer. */
export type WebhookRepoResult = {
  repository_id: string;
  full_name: string;
  status: "registered" | "error";
  hook_id?: string;
  created?: boolean;
  message?: string;
};

/** The answer of rotating a connection's secret or registering its webhooks. */
export type WebhookResponse = {
  delivery_url?: string;
  /** The new secret, shown once; absent when registering. */
  secret?: string;
  repositories: WebhookRepoResult[];
  register_error?: string;
};

export type WebhookState = { label: string; tone: "neutral" | "ok" | "warn"; detail?: string };

/** The days the receiver keeps deliveries (D155): a connection with none has had none this long. */
export const WEBHOOK_DELIVERY_DAYS = 7;

/** "Last event 3 min ago": when the receiver last accepted a delivery. */
export function lastDeliveryLabel(iso: string, now: Date = new Date()): string {
  return `Last event ${ago(iso, now)}`;
}

/**
 * What Settings says about a connection's webhooks. A connection with a secret
 * set says whether deliveries arrive: that is what shows a webhook that was
 * never set up, or stopped, in the App or at the provider.
 */
export function webhookState(
  c: Pick<GitConnection, "webhook_supported" | "webhook_secret_set" | "webhook_url" | "webhook_automatic" | "auth_type"> &
    Partial<Pick<GitConnection, "webhook_last_delivery_at">>,
  now: Date = new Date(),
): WebhookState {
  if (!c.webhook_supported) return { label: "Not supported", tone: "neutral" };
  const app = c.auth_type === "github_app";
  const detail = app ? "Set in the GitHub App" : c.webhook_automatic ? "Registered by Frankie" : undefined;
  // A delivery that arrived beats what is configured: it shows the hook works.
  if (c.webhook_secret_set && c.webhook_last_delivery_at) {
    return { label: `Receiving · ${ago(c.webhook_last_delivery_at, now)}`, tone: "ok", detail };
  }
  if (app && !c.webhook_secret_set) return { label: "Set in the GitHub App", tone: "neutral" };
  if (!app && !c.webhook_url) return { label: c.webhook_secret_set ? "Secret set, no public URL" : "No public URL", tone: "warn" };
  if (!app && !c.webhook_secret_set) {
    return c.webhook_automatic ? { label: "Pending", tone: "warn" } : { label: "Manual", tone: "neutral" };
  }
  return { label: `No deliveries in ${WEBHOOK_DELIVERY_DAYS} days`, tone: "warn", detail };
}

/** How many repositories of a register answer failed. */
export function webhookFailures(r: Pick<WebhookResponse, "repositories">): number {
  return r.repositories.filter((x) => x.status === "error").length;
}

/**
 * The webhook Frankie registered on a repository, shown only while the
 * repository is on a token connection: an App's deliveries come from the App,
 * so a hook recorded before the repository moved to one is stale.
 */
export function registeredHook(
  r: Pick<Repository, "connection_id" | "webhook">,
  connections: Pick<GitConnection, "id" | "auth_type">[],
): Repository["webhook"] {
  const c = connections.find((x) => x.id === r.connection_id);
  return c?.auth_type === "token" ? r.webhook : undefined;
}

/** One recorded admin change to a connection or repository (D181). */
export type SettingsChange = {
  id: string;
  kind: string;
  subject: string;
  actor: string;
  detail: Record<string, unknown>;
  created_at: string;
};

/** What the confirmation dialog of a destructive action says (D181). */
export type Confirmation = {
  title: string;
  /** Plain sentences naming exactly what is affected. */
  lines: string[];
  /** The action the server refuses: no confirm button is offered. */
  blocked: boolean;
  /** Text the person must type to enable the confirm button; null for none. */
  typeToConfirm: string | null;
  confirmLabel: string;
};

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/** The dialog for deleting a repository: names the repository, its project, its issues and the rule that removes the project. */
export function deleteRepositoryConfirmation(r: Repository): Confirmation {
  const issues = r.project_issue_count ?? 0;
  const releases = r.project_release_count ?? 0;
  const repos = r.project_repository_count ?? 0;
  const lines = [`Removes the registration of ${r.full_name} (connection ${r.connection_name}). The repository itself is not touched on ${providerLabel(r.provider)}.`];
  let blocked = false;
  if (!r.project_id) {
    lines.push("It is not linked to a project.");
  } else {
    const project = `${r.project_name ?? "?"} (${(r.project_key_prefix ?? "").toUpperCase()})`;
    lines.push(`Project ${project} has ${plural(issues, "issue")} and ${plural(releases, "release")}.`);
    if (r.project_primary && repos > 1) {
      blocked = true;
      lines.push(`It is the primary repository of ${project}, which has ${repos - 1} other ${repos - 1 === 1 ? "repository" : "repositories"}: unlink them in the project's settings first. The server refuses this deletion.`);
    } else if (repos <= 1) {
      lines.push(issues === 0 && releases === 0
        ? `It is the project's last repository and the project has no issues or releases, so the project ${project} is deleted too.`
        : `It is the project's last repository. The project is kept, because it has issues or releases, but it will have no repository: nothing can run until you add one back.`);
    } else {
      lines.push(`The project keeps its other ${repos - 1} ${repos - 1 === 1 ? "repository" : "repositories"}.`);
    }
  }
  return {
    title: `Delete ${r.full_name}?`,
    lines,
    blocked,
    typeToConfirm: !blocked && r.project_id && issues > 0 ? r.full_name : null,
    confirmLabel: "Delete repository",
  };
}

/** The dialog for deleting a connection. The server refuses one that still has repositories. */
export function deleteConnectionConfirmation(c: GitConnection): Confirmation {
  return {
    title: `Delete connection ${c.name}?`,
    lines: [
      `Removes the ${providerLabel(c.provider)} connection ${c.name} and its stored credential. The credential cannot be recovered; paste it again to restore the connection.`,
      c.repository_count > 0
        ? `${plural(c.repository_count, "repository", "repositories")} still use it: remove them first. The server refuses this deletion.`
        : "No repositories use it.",
    ],
    blocked: c.repository_count > 0,
    typeToConfirm: null,
    confirmLabel: "Delete connection",
  };
}

/** The dialog for rotating a webhook secret that already exists: the old one stops working at once. */
export function rotateSecretConfirmation(c: GitConnection): Confirmation {
  return {
    title: `Rotate the webhook secret of ${c.name}?`,
    lines: [
      "The current secret stops working immediately: deliveries signed with it are dropped until the webhooks use the new one.",
      c.webhook_automatic
        ? "Frankie registers the new secret in this connection's repositories' hooks. The new secret is shown once."
        : "Webhooks of this connection are not registered by Frankie: paste the new secret, shown once, into each hook yourself.",
    ],
    blocked: false,
    typeToConfirm: null,
    confirmLabel: "Rotate secret",
  };
}

/** Whether what was typed confirms the action; surrounding space is ignored, case is not. */
export function confirmationMatches(expected: string | null, typed: string): boolean {
  return expected === null || typed.trim() === expected;
}

/** One line of the recent changes list. */
export function settingsChangeLabel(c: SettingsChange): string {
  const verbs: Record<string, string> = {
    "repository.created": "added repository",
    "repository.updated": "edited repository",
    "repository.deleted": "deleted repository",
    "connection.created": "added connection",
    "connection.updated": "edited connection",
    "connection.deleted": "deleted connection",
    "webhook_secret.rotated": "rotated the webhook secret of",
  };
  return `${c.actor} ${verbs[c.kind] ?? c.kind} ${c.subject}`;
}
