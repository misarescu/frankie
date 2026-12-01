// Git host connections and repositories managed in Settings > Git connections (M11).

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
  capabilities: ProviderCapabilities;
  warnings?: string[];
  /** The last result of registering this repository's webhook; absent if none was tried. */
  webhook?: RepositoryWebhook;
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

export type WebhookState = { label: string; tone: "neutral" | "ok" | "warn" };

/** What Settings says about a connection's webhooks. */
export function webhookState(
  c: Pick<GitConnection, "webhook_supported" | "webhook_secret_set" | "webhook_url" | "webhook_automatic" | "auth_type">,
): WebhookState {
  if (!c.webhook_supported) return { label: "Not supported", tone: "neutral" };
  if (c.auth_type === "github_app") return { label: "Set in the GitHub App", tone: "neutral" };
  if (!c.webhook_url) return { label: c.webhook_secret_set ? "Secret set, no public URL" : "No public URL", tone: "warn" };
  if (c.webhook_automatic) return { label: c.webhook_secret_set ? "Automatic" : "Pending", tone: c.webhook_secret_set ? "ok" : "warn" };
  return { label: "Manual", tone: "neutral" };
}

/** How many repositories of a register answer failed. */
export function webhookFailures(r: Pick<WebhookResponse, "repositories">): number {
  return r.repositories.filter((x) => x.status === "error").length;
}
