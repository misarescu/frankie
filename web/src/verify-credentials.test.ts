import { expect, test } from "bun:test";
import { blankForm, byTarget, requestOf, type VerifyCredential } from "./verify-credentials";

const cred = (target: string, name: string): VerifyCredential => ({ id: `${target}-${name}`, target, name, secret_hint: "...abcd", created_at: "", updated_at: "" });

// M20, D247: a new credential names its target and an environment variable.
test("M20: a new credential needs a target, a variable name and a secret", () => {
  const form = { target: "staging", name: "ADMIN_PASSWORD", secret: "hunter2" };
  expect(requestOf(form, { create: true })).toEqual({ ok: true, request: { target: "staging", name: "ADMIN_PASSWORD", secret: "hunter2" } });
  expect(requestOf({ ...form, target: "" }, { create: true })).toEqual({ ok: false, error: "Pick the target the credential is for." });
  for (const name of ["", "admin_password", "1ADMIN", "ADMIN-PASSWORD", "A".repeat(65)]) {
    expect(requestOf({ ...form, name }, { create: true }).ok).toBe(false);
  }
  expect(requestOf({ ...form, secret: "  " }, { create: true })).toEqual({ ok: false, error: "The secret is required." });
  expect(requestOf({ ...form, secret: "x".repeat(4097) }, { create: true }).ok).toBe(false);
});

// The secret keeps its spaces: a password may start or end with one.
test("M20: a secret is sent as typed", () => {
  const r = requestOf({ target: "staging", name: "PW", secret: " pass word " }, { create: true });
  expect(r.ok && r.request.secret).toBe(" pass word ");
});

// A rotation changes the secret and nothing else.
test("M20: a rotation sends only the secret", () => {
  expect(requestOf({ target: "staging", name: "PW", secret: "new" }, { create: false })).toEqual({ ok: true, request: { secret: "new" } });
  expect(requestOf({ ...blankForm("staging"), secret: "" }, { create: false }).ok).toBe(false);
});

test("M20: credentials group under the configured targets, strays last", () => {
  const list = [cred("staging", "A"), cred("old", "B"), cred("prod-smoke", "C"), cred("staging", "D")];
  const got = byTarget(["staging", "prod-smoke", "empty"], list);
  expect(got.map((g) => [g.target, g.known, g.credentials.map((c) => c.name)])).toEqual([
    ["staging", true, ["A", "D"]], ["prod-smoke", true, ["C"]], ["empty", true, []], ["old", false, ["B"]],
  ]);
});
