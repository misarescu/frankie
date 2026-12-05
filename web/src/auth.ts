// Authentication types, permission helpers and session-backed fetch (M10, D144-D147; M15.2, D187, D188).
// Browser requests carry the HttpOnly session cookie (`__Host-frankie_session` over HTTPS, `frankie_session` over plain HTTP) automatically
// (same-origin); no token is stored in localStorage.

// A permission is a key of the closed catalogue GET /api/roles returns (D188).
// The ones the UI checks are named here; any other key is carried as a string.
export type Permission =
  | "project.view" | "issues.run" | "issues.write" | "specs.edit" | "gates.changes" | "gates.releases"
  | "agents.interact" | "verify.run" | "workflows.edit" | "project.settings" | "members.manage";

// What a person holds in one project: the name of their role and its permissions.
export type ProjectAccess = { role: string; permissions: string[] };
export type SSOProvider = "google" | "gitlab" | "github";

export type SSOProviderInfo = { id: SSOProvider; name: string };

export type AuthProviders = {
  password: boolean;
  sso: SSOProviderInfo[];
};

export type UserIdentity = {
  id: string;
  provider: SSOProvider;
  email?: string;
  login?: string;
  created_at: string;
};

export type User = {
  id: string;
  username: string;
  display_name: string;
  email?: string;
  // A deployment administrator sees and does everything (D187).
  admin: boolean;
  has_password: boolean;
  disabled_at?: string;
  created_at: string;
  identities?: UserIdentity[];
  // The role the person holds in each of their projects, by key prefix. Only
  // on the users list (admin).
  project_roles?: Record<string, string>;
};

// Me is the signed-in person with the projects they belong to and what they
// may do in each (GET /api/auth/me).
export type Me = User & { projects: Record<string, ProjectAccess> };

// meFrom is the signed-in Me after a write that answers with the user alone
// (sign-in, an accepted invite, a profile edit): the projects and the access
// already known stay, since only /api/auth/me reports them. Writing the bare
// user would leave Me without projects, and every page reading them would fail.
export function meFrom(user: User, known?: Me | null): Me {
  return { ...user, admin: user.admin ?? known?.admin ?? false, projects: known?.projects ?? {} };
}

// An InviteProject names a project and the role an invited person gets there.
// The API words the project key as `project` when writing and may use `prefix`
// when it reads an invite back.
export type InviteProject = { project?: string; prefix?: string; role: string };

export type APIToken = {
  id: string;
  name: string;
  token_prefix: string;
  last_used_at?: string;
  expires_at?: string;
  revoked_at?: string;
  created_at: string;
};

export type Invite = {
  id: string;
  email?: string;
  admin: boolean;
  projects: InviteProject[];
  invited_by?: string;
  expires_at: string;
  accepted_at?: string;
  created_at: string;
};

export type InvitePreview = {
  email?: string;
  admin: boolean;
  projects: InviteProject[];
  expires_at: string;
};

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// Fired on window when an authenticated API call returns 401 so the shell
// redirects back to /login.
export const AUTH_UNAUTHORIZED = "frankie:unauthorized";

export function notifyUnauthorized() {
  if (typeof window !== "undefined") {
    window.dispatchEvent(new Event(AUTH_UNAUTHORIZED));
  }
}

// can says whether the person holds a permission in a project (by its key
// prefix). A deployment administrator holds every one in every project.
export function can(me: Pick<Me, "admin" | "projects"> | null | undefined, project: string | undefined, perm: Permission): boolean {
  if (!me) return false;
  if (me.admin) return true;
  return project !== undefined && (me.projects?.[project]?.permissions.includes(perm) ?? false);
}

// issueProject is the key prefix of the project an issue key belongs to
// ("frk-42" is "frk"), or undefined for no key.
export function issueProject(issueKey?: string): string | undefined {
  const at = issueKey?.lastIndexOf("-") ?? -1;
  return issueKey && at > 0 ? issueKey.slice(0, at) : undefined;
}

// inviteProjectKey is the key prefix an invite's project row names.
export function inviteProjectKey(p: InviteProject): string {
  return p.project ?? p.prefix ?? "";
}

// accessSummary is the short line under a person's name: their role in the
// one project they belong to, or how many projects they belong to.
export function accessSummary(projects: Record<string, ProjectAccess>): string {
  const all = Object.entries(projects);
  if (all.length === 0) return "No projects";
  if (all.length === 1) return `${all[0]![1].role || "member"} of ${all[0]![0]}`;
  return `${all.length} projects`;
}

// accessText words what an invite or a user gets: "administrator" and each
// project with its role, or "no projects".
export function accessText(admin: boolean, projects: Record<string, string>): string {
  const parts = Object.entries(projects).sort(([a], [b]) => a.localeCompare(b)).map(([k, r]) => `${k}: ${r}`);
  return [...(admin ? ["administrator"] : []), ...parts].join(", ") || "no projects";
}

export function displayUserName(user: Pick<User, "display_name" | "username">): string {
  return user.display_name.trim() || user.username;
}

// initials are what a person's avatar shows (D225): the first letters of the
// first two words of their name, or the first two letters of a one-word name.
export function initials(name: string): string {
  const words = name.trim().split(/\s+/).filter(Boolean);
  if (words.length === 0) return "?";
  const pick = words.length > 1 ? [...words[0]!].slice(0, 1).concat([...words[1]!].slice(0, 1)) : [...words[0]!].slice(0, 2);
  return pick.join("").toUpperCase();
}

// safeNextPath ensures ?next= stays on this origin and never loops onto auth pages.
export function safeNextPath(raw: string | undefined): string {
  if (!raw) return "/";
  const trimmed = raw.trim();
  if (!trimmed.startsWith("/") || trimmed.startsWith("//") || trimmed.includes("\\")) return "/";
  // A browser drops a tab or newline inside a URL, so "/\t/evil.com" would be "//evil.com" (M20.1, D263).
  if (/[\u0000-\u001f\u007f]/.test(trimmed)) return "/";
  if (trimmed === "/login" || trimmed.startsWith("/login?") || trimmed.startsWith("/invite/")) return "/";
  return trimmed;
}

// isServerPath says a next path is answered by the control plane, not by this
// app (M20.1, D263: the preview handshake at /api/previews/authorize), so the
// browser must load it rather than the router try to match it.
export function isServerPath(path: string): boolean {
  return path === "/api" || path.startsWith("/api/") || path.startsWith("/api?");
}

const SSO_ERRORS: Record<string, string> = {
  sso_failed: "Sign-in with the identity provider did not complete. Please try again.",
  sso_denied: "Sign-in was canceled at the identity provider.",
  invalid_state: "Your sign-in session expired before returning from the provider. Please try again.",
  missing_code: "The identity provider did not return an authorization code. Please try again.",
  not_allowed: "Your account is not invited or on the sign-in allowlist for this Frankie deployment.",
  account_disabled: "Your Frankie account has been disabled. Ask an administrator for help.",
  identity_in_use: "That external account is already linked to another Frankie user.",
  already_linked: "That external account is already linked to another Frankie user.",
  link_failed: "Could not link that external account. Please try again.",
  session_required: "Please sign in again before linking an external account.",
  invite_invalid: "That invite is invalid, expired, or restricted to a different email address.",
  provision_failed: "Could not create your Frankie account from SSO. Ask an administrator for help.",
  session_failed: "Could not start your session. Please try again.",
  provider_unavailable: "That sign-in provider is not enabled on this deployment.",
  provider_disabled: "That sign-in provider is not enabled on this deployment.",
};

export function ssoErrorMessage(code: string | undefined): string | null {
  if (!code) return null;
  return SSO_ERRORS[code] ?? "Sign-in failed. Please try again.";
}

// withSession wraps fetch for session-authenticated writes: sends same-origin
// cookies, triggers AUTH_UNAUTHORIZED on 401, and surfaces clear 403 errors.
export function withSession(fetchFn: Fetch, onUnauthorized: () => void = () => {}): Fetch {
  return async (input, init) => {
    const r = await fetchFn(input, { credentials: "same-origin", ...init });
    if (r.status === 401) {
      onUnauthorized();
      throw new Error("Your session has expired; please sign in again.");
    }
    return r;
  };
}

export const apiFetch: Fetch = withSession(
  (input, init) => fetch(input, init),
  notifyUnauthorized,
);
