import { expect, test } from "bun:test";
import { canResume, cleanupDue, rolloutRail, rolloutValue, changeText, cleanupIssue, cleanupSentence, parseCleanupDays, putProjectSettings, resumeFlagRollout, rolloutProgress, rolloutStatus, type RolloutStatus, stateLabel, stateTone, stepLabel, type Flag } from "./flags";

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
  expect(changeText({ setting: "name", from: "Old", to: "New", by: "ana", at })).toBe("Renamed from Old to New"); // D183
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

// M13 D161: a flag's rollout, from the steps its API row carries.
const steps: Flag["steps"] = [
  { name: "internal", approval: true },
  { name: "test-pool", approval: false },
  { name: "percentage", percentage: 25, approval: true },
  { name: "full", approval: true },
];
const rollout = (f: Partial<Flag>) => ({ steps, next_step: 0, ...f });
const openGate = { step_run_id: "s", run_id: "r", step: "percentage-25", expires_at: "2026-12-01T00:00:00Z" };

test("M13 D161: a step reads as who it opens the flag to", () => {
  expect(steps.map(stepLabel)).toEqual(["Internal users", "Test pool", "25%", "Everyone"]);
});

test("M13 D161: the progress row marks the steps reached, the one waited at and the ones after", () => {
  const row = (f: Partial<Flag>) => rolloutProgress(rollout(f)).map((p) => p.status);
  expect(row({})).toEqual(["next", "later", "later", "later"]);
  expect(row({ next_step: 2 })).toEqual(["done", "done", "next", "later"]);
  expect(row({ next_step: 2, rolling: true, gate: openGate })).toEqual(["done", "done", "waiting", "later"]);
  expect(row({ next_step: 4 })).toEqual(["done", "done", "done", "done"]);
  expect(rolloutProgress(rollout({})).map((p) => p.approval)).toEqual([true, false, true, true]);
  expect(rolloutProgress({ steps: [], next_step: 0 })).toEqual([]);
});

test("M13 D161: a rollout is idle, running, waiting at a gate, held or done; a member resumes a held or idle one", () => {
  const cases: [Partial<Flag>, RolloutStatus, boolean][] = [
    [{}, "idle", true],
    [{ held_reason: "step internal: rejected by ana" }, "held", true],
    [{ rolling: true }, "running", false],
    [{ rolling: true, gate: openGate }, "waiting", false],
    [{ next_step: 4 }, "done", false],
    [{ steps: [] }, "none", false],
  ];
  for (const [f, status, resumable] of cases) {
    expect(rolloutStatus(rollout(f))).toBe(status);
    expect(canResume(rollout(f))).toBe(resumable);
  }
});

test("M13 D161: resuming posts to the flag's rollout and says why it was refused", async () => {
  const seen: { url: string; init?: RequestInit }[] = [];
  const ok = async (url: string, init?: RequestInit) => { seen.push({ url, init }); return new Response(JSON.stringify({ from: 2 }), { status: 202 }); };
  await resumeFlagRollout(ok, "gc", "new-ui");
  expect(seen[0]!.url).toBe("/api/projects/gc/flags/new-ui/rollout");
  expect(seen[0]!.init?.method).toBe("POST");

  const refused = async () => new Response("a rollout of the flag is running\n", { status: 409 });
  await expect(resumeFlagRollout(refused, "gc", "new-ui")).rejects.toThrow("a rollout of the flag is running");
  const bare = async () => new Response("", { status: 403 });
  await expect(resumeFlagRollout(bare, "gc", "new-ui")).rejects.toThrow("status 403");
});

test("M13 D163: a flag shows its cleanup issue, or the provider's link until it is synced", () => {
  expect(cleanupIssue({ cleanup_issue_key: "gc-31", cleanup_issue_ref: "https://github.com/a/b/issues/9" })).toEqual({ kind: "issue", key: "gc-31" });
  expect(cleanupIssue({ cleanup_issue_ref: "https://github.com/a/b/issues/9" })).toEqual({ kind: "external", href: "https://github.com/a/b/issues/9" });
  expect(cleanupIssue({ cleanup_issue_ref: "javascript:alert(1)" })).toEqual({ kind: "none" });
  expect(cleanupIssue({})).toEqual({ kind: "none" });
});

test("a flag's rollout rail shows the steps reached and how it moves", () => {
  const steps = [{ name: "internal", approval: false }, { name: "test-pool", approval: true }, { name: "percentage", percentage: 25, approval: true }, { name: "full", approval: true }] as Flag["steps"];
  expect(rolloutValue({ steps, next_step: 1, state: "internal" })).toBe(25);
  expect(rolloutValue({ steps, next_step: 4, state: "full" })).toBe(100);
  expect(rolloutValue({ steps: [], next_step: 0, state: "off" })).toBe(0);
  expect(rolloutRail({ steps, next_step: 4, state: "full" })).toBe("done");
  expect(rolloutRail({ steps, next_step: 2, state: "percentage", held_reason: "no" })).toBe("running");
  expect(rolloutRail({ steps, next_step: 0, state: "off" })).toBe("idle");
});

test("the cleanup list says in how many days the issue opens", () => {
  const now = new Date("2026-12-05T12:00:00Z");
  expect(cleanupDue({ at_full_since: "2026-12-01T12:00:00Z" }, 14, now)).toBe("in 10 days");
  expect(cleanupDue({ at_full_since: "2026-11-01T12:00:00Z" }, 14, now)).toBe("due now");
  expect(cleanupDue({ at_full_since: "2026-12-01T12:00:00Z", cleanup_issue_key: "gc-9" }, 14, now)).toBeUndefined();
  expect(cleanupDue({}, 14, now)).toBeUndefined();
  expect(cleanupDue({ at_full_since: "2026-12-05T00:00:00Z" }, undefined, now)).toBeUndefined();
});
