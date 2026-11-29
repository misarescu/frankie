import { expect, test } from "bun:test";
import { changeText, cleanupIssue, cleanupSentence, parseCleanupDays, putProjectSettings, stateLabel, stateTone } from "./flags";

test("M13 D159: a flag's rollout reads as who sees the feature", () => {
  expect(stateLabel({ state: "off", percentage: 0 })).toBe("Off");
  expect(stateLabel({ state: "internal", percentage: 0 })).toBe("Internal users");
  expect(stateLabel({ state: "test_pool", percentage: 0 })).toBe("Test pool");
  expect(stateLabel({ state: "percentage", percentage: 25 })).toBe("25% of users");
  expect(stateLabel({ state: "full", percentage: 0 })).toBe("Everyone");
  expect(stateTone("off")).toBe("neutral");
  expect(stateTone("percentage")).toBe("primary");
  expect(stateTone("full")).toBe("ok");
});

test("M13 D154: the cleanup days are a whole number from 0 to 365", () => {
  expect(parseCleanupDays("14")).toEqual({ days: 14 });
  expect(parseCleanupDays(" 0 ")).toEqual({ days: 0 });
  expect(parseCleanupDays("365")).toEqual({ days: 365 });
  for (const bad of ["", "-1", "1.5", "soon", "1e2"]) expect(parseCleanupDays(bad)).toHaveProperty("error");
  expect(parseCleanupDays("366")).toEqual({ error: "At most 365 days." });
});

test("M13 D154: the settings page says when the cleanup issue opens", () => {
  expect(cleanupSentence(14)).toBe("The cleanup issue opens when a flag has been at everyone for 14 days.");
  expect(cleanupSentence(1)).toContain("for 1 day.");
  expect(cleanupSentence(0)).toBe("The cleanup issue opens as soon as a flag reaches everyone.");
});

test("M13 D154: a change in the history names the values", () => {
  const at = "2026-11-29T10:00:00Z";
  expect(changeText({ setting: "flag_cleanup_days", from: "14", to: "1", by: "ana", at })).toBe("Flag cleanup changed from 14 days to 1 day");
  expect(changeText({ setting: "other", from: "a", to: "b", by: "ana", at })).toBe("other changed from a to b");
});

test("M13 D154: saving puts the days to the project's settings and returns them", async () => {
  const seen: { url: string; init?: RequestInit }[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => {
    seen.push({ url, init });
    return new Response(JSON.stringify({ flagsEnabled: true, flagCleanupDays: 30, changes: [] }), { status: 200 });
  };
  const got = await putProjectSettings(fetchFn, "gc", 30);
  expect(got.flagCleanupDays).toBe(30);
  expect(seen[0]?.url).toBe("/api/projects/gc/settings");
  expect(seen[0]?.init?.method).toBe("PUT");
  expect(JSON.parse(String(seen[0]?.init?.body))).toEqual({ flagCleanupDays: 30 });
});

test("M13 D154: a refused save says why", async () => {
  const fetchFn = async () => new Response("flagCleanupDays must be between 0 and 365\n", { status: 400 });
  await expect(putProjectSettings(fetchFn, "gc", 400)).rejects.toThrow("flagCleanupDays must be between 0 and 365");
  const forbidden = async () => new Response("", { status: 403 });
  await expect(putProjectSettings(forbidden, "gc", 3)).rejects.toThrow("status 403");
});

test("M13 D163: a flag shows its cleanup issue, or the provider's link until it is synced", () => {
  expect(cleanupIssue({ cleanup_issue_key: "gc-31", cleanup_issue_ref: "https://github.com/a/b/issues/9" })).toEqual({ kind: "issue", key: "gc-31" });
  expect(cleanupIssue({ cleanup_issue_ref: "https://github.com/a/b/issues/9" })).toEqual({ kind: "external", href: "https://github.com/a/b/issues/9" });
  expect(cleanupIssue({ cleanup_issue_ref: "javascript:alert(1)" })).toEqual({ kind: "none" });
  expect(cleanupIssue({})).toEqual({ kind: "none" });
});
