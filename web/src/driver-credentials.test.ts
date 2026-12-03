import { expect, test } from "bun:test";
import { blankForm, formOf, kindLabel, requestOf, type DriverCredential } from "./driver-credentials";

const stored: DriverCredential = {
  id: "c1", name: "ghcr", kind: "oci-registry", endpoint: "ghcr.io", username: "bot", secret_hint: "••••77c1", created_at: "", updated_at: "",
};

test("M17 D207: a new Argo CD credential needs a slug name, a bare server URL and a secret", () => {
  const form = { ...blankForm(), name: "stage-argocd", endpoint: "https://argocd.example.com/", secret: "tok" };
  expect(requestOf(form, { create: true, kind: "argocd" })).toEqual({
    ok: true, request: { name: "stage-argocd", kind: "argocd", endpoint: "https://argocd.example.com/", secret: "tok" },
  });
  for (const bad of [{ name: "Stage" }, { name: "" }, { endpoint: "argocd.example.com" }, { endpoint: "https://argocd.example.com/api" },
    { endpoint: "https://u:p@argocd.example.com" }, { endpoint: "ftp://argocd.example.com" }, { secret: "" }, { secret: "a b" }]) {
    expect(requestOf({ ...form, ...bad }, { create: true, kind: "argocd" }).ok).toBe(false);
  }
});

test("M17 D207: a registry takes a host without a scheme and needs a username", () => {
  const form = { name: "ghcr", endpoint: "registry.example.com:5000", username: "bot", secret: "tok" };
  const ok = requestOf(form, { create: true, kind: "oci-registry" });
  expect(ok).toEqual({ ok: true, request: { name: "ghcr", kind: "oci-registry", endpoint: "registry.example.com:5000", username: "bot", secret: "tok" } });
  for (const bad of [{ endpoint: "https://ghcr.io" }, { endpoint: "ghcr.io/org" }, { endpoint: "" }, { username: " " }]) {
    expect(requestOf({ ...form, ...bad }, { create: true, kind: "oci-registry" }).ok).toBe(false);
  }
  // An Argo CD credential never sends a username.
  const argo = requestOf({ name: "a", endpoint: "http://argocd.svc", username: "ignored", secret: "t" }, { create: true, kind: "argocd" });
  expect(argo.ok && "username" in argo.request).toBe(false);
});

test("M17 D207: an edit leaves the secret out when empty, so the stored one is kept", () => {
  const form = { ...formOf(stored), endpoint: "ghcr.io:443" };
  expect(form.secret).toBe("");
  expect(requestOf(form, { create: false, kind: stored.kind })).toEqual({ ok: true, request: { endpoint: "ghcr.io:443", username: "bot" } });
  expect(requestOf({ ...form, secret: "new" }, { create: false, kind: stored.kind })).toEqual({
    ok: true, request: { endpoint: "ghcr.io:443", username: "bot", secret: "new" },
  });
});

test("M17 D207: kinds have readable labels", () => {
  expect(kindLabel("argocd")).toBe("Argo CD");
  expect(kindLabel("oci-registry")).toBe("OCI registry");
});
