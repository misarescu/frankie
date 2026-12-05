// Verify credentials (M20, D247, D252): the secrets a Verify run's session gets
// as environment variables, per project and target, kept in the project's
// settings. The secret is write-only: the API returns a hint of its end.

export type VerifyCredential = {
  id: string;
  target: string;
  /** The environment variable the session reads it from. */
  name: string;
  secret_hint: string;
  created_by?: string;
  updated_by?: string;
  created_at: string;
  updated_at: string;
};

export type VerifyCredentialForm = { target: string; name: string; secret: string };

export type VerifyCredentialRequest = { target?: string; name?: string; secret: string };

export type RequestResult = { ok: true; request: VerifyCredentialRequest } | { ok: false; error: string };

export const blankForm = (target = ""): VerifyCredentialForm => ({ target, name: "", secret: "" });

const MAX_SECRET = 4096;
const nameRE = /^[A-Z][A-Z0-9_]{0,63}$/;
const targetRE = /^[a-z][a-z0-9-]{0,39}$/;

/**
 * The request a form makes, or the first thing wrong with it in the person's
 * words (the API checks the same again). A rotation sends only the secret: a
 * credential's target and name do not change.
 */
export function requestOf(form: VerifyCredentialForm, mode: { create: boolean }): RequestResult {
  if (mode.create) {
    if (!targetRE.test(form.target)) return { ok: false, error: "Pick the target the credential is for." };
    if (!nameRE.test(form.name)) {
      return { ok: false, error: "Name must be an environment variable name: capital letters, digits and underscores, starting with a letter." };
    }
  }
  if (form.secret.trim() === "") return { ok: false, error: "The secret is required." };
  if (form.secret.length > MAX_SECRET) return { ok: false, error: "The secret is longer than 4096 characters." };
  return { ok: true, request: mode.create ? { target: form.target, name: form.name, secret: form.secret } : { secret: form.secret } };
}

// byTarget groups credentials under the targets, those of a target the config
// does not name (any more) last. Each group's credentials keep the API's order.
export function byTarget(targets: string[], credentials: VerifyCredential[]): { target: string; known: boolean; credentials: VerifyCredential[] }[] {
  const groups = targets.map((target) => ({ target, known: true, credentials: credentials.filter((c) => c.target === target) }));
  const strays = [...new Set(credentials.map((c) => c.target).filter((t) => !targets.includes(t)))].sort();
  return [...groups, ...strays.map((target) => ({ target, known: false, credentials: credentials.filter((c) => c.target === target) }))];
}
