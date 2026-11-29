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
  capabilities: ProviderCapabilities;
  warnings?: string[];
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
