// Driver credentials managed in Settings > Driver credentials (M17, D207): what
// the argocd and registry release drivers log in with. The secret is
// write-only: the API returns a hint of its end, never the secret.

export type DriverCredentialKind = "argocd" | "oci-registry";

export const driverCredentialKinds: DriverCredentialKind[] = ["argocd", "oci-registry"];

export type DriverCredential = {
  id: string;
  name: string;
  kind: DriverCredentialKind;
  /** The Argo CD server's URL, or the registry's host. */
  endpoint: string;
  /** The registry user; absent for Argo CD. */
  username?: string;
  secret_hint: string;
  created_by?: string;
  updated_by?: string;
  created_at: string;
  updated_at: string;
};

export type DriverCredentialRequest = {
  name?: string;
  kind?: DriverCredentialKind;
  endpoint: string;
  username?: string;
  secret?: string;
};

export type DriverCredentialForm = { name: string; endpoint: string; username: string; secret: string };

export type RequestResult = { ok: true; request: DriverCredentialRequest } | { ok: false; error: string };

export function kindLabel(kind: DriverCredentialKind): string {
  return kind === "argocd" ? "Argo CD" : "OCI registry";
}

export function kindHelp(kind: DriverCredentialKind): string {
  return kind === "argocd"
    ? "The Argo CD server and an account's API token, for the argocd driver."
    : "A registry and a user and token that may push to it, for the registry driver.";
}

export function endpointPlaceholder(kind: DriverCredentialKind): string {
  return kind === "argocd" ? "https://argocd.example.com" : "ghcr.io";
}

export function blankForm(): DriverCredentialForm {
  return { name: "", endpoint: "", username: "", secret: "" };
}

export function formOf(c: DriverCredential): DriverCredentialForm {
  return { name: c.name, endpoint: c.endpoint, username: c.username ?? "", secret: "" };
}

const nameRE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const registryHostRE = /^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$/;

/**
 * The request a form makes, or the first thing wrong with it, in the person's
 * words (the API checks the same again). On create the secret is required; on
 * update an empty secret stays out of the request so the stored one is kept.
 */
export function requestOf(form: DriverCredentialForm, mode: { create: boolean; kind: DriverCredentialKind }): RequestResult {
  const kind = mode.kind;
  const name = form.name.trim();
  if (mode.create && !nameRE.test(name)) {
    return { ok: false, error: "Name must be lowercase letters, digits and dashes, starting and ending with a letter or digit." };
  }
  const endpoint = form.endpoint.trim();
  if (kind === "argocd") {
    let u: URL | null = null;
    try {
      u = new URL(endpoint);
    } catch {
      u = null;
    }
    if (!u || (u.protocol !== "http:" && u.protocol !== "https:") || !u.host) {
      return { ok: false, error: "The endpoint must be an http(s) URL such as https://argocd.example.com." };
    }
    if (u.username || u.password || u.search || u.hash || (u.pathname !== "" && u.pathname !== "/")) {
      return { ok: false, error: "The endpoint must be the server's address only, with no credentials, path or query." };
    }
  } else if (!registryHostRE.test(endpoint.toLowerCase())) {
    return { ok: false, error: "The endpoint must be a registry host with an optional port, such as ghcr.io, with no scheme or path." };
  }
  const username = form.username.trim();
  if (kind === "oci-registry" && !username) return { ok: false, error: "A registry needs a username." };
  const secret = form.secret.trim();
  if (mode.create && !secret) return { ok: false, error: "The secret is required." };
  if (/\s/.test(secret)) return { ok: false, error: "The secret must not contain whitespace." };
  const request: DriverCredentialRequest = { endpoint, ...(kind === "oci-registry" ? { username } : {}) };
  if (mode.create) {
    request.name = name;
    request.kind = kind;
  }
  if (secret) request.secret = secret;
  return { ok: true, request };
}
