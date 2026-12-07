import { expect, test } from "bun:test";
import { gateChecks, releaseLabel, verifyOnRelease } from "./gate-checks";
import type { Deployment } from "./releases";
import type { VerifyRun } from "./verify";

const now = new Date().toISOString();
const run = (over: Partial<VerifyRun> = {}): VerifyRun => ({
  id: "v1", project: "gc", target: "staging", trigger: "schedule", status: "passed", summary: "", findings: 0, evidence: 0, cost_usd: 0, budget_usd: 3,
  created_at: now, finished_at: now, ...over,
});
const staging = (over: Partial<Deployment> = {}): Deployment => ({ stage: "staging", driver: "flux", status: "succeeded", ...over });
const rel = { id: "r2", version: "v0.6.2", sha: "abcdef1234567890" };
const rows = (g: Parameters<typeof gateChecks>[0]) => gateChecks(g).map((r) => `${r.status} | ${r.title} | ${r.detail}${r.muted ? " | muted" : ""}`);

// D281: the gate lists each check before its stage with a badge.
test("D281: a release gate lists its stage checks and its own Verify run", () => {
  expect(gateChecks({})).toEqual([]);
  expect(rows({
    release: rel, verify_target: "staging", verify_on_release: true,
    release_stages: [staging({ verification: { passed: true, summary: "12 of 12 requests passed" } })],
    verify: run({ trigger: "release", release: rel, status: "failed", findings: 2 }),
  })).toEqual([
    "passed | Staging checks | 12 of 12 requests passed",
    "failed | Staging Verify | on v0.6.2: 2 findings, just now",
  ]);
  const verify = gateChecks({ release: rel, verify_target: "staging", verify_on_release: true, verify: run({ status: "failed", findings: 2 }) }).at(-1);
  expect(verify?.tone).toBe("bad");
  expect(verify?.runId).toBe("v1");
});

test("D281: a Verify run that is going, inconclusive or could not run says so", () => {
  const own = { release: rel, verify_target: "staging", verify_on_release: true };
  expect(rows({ ...own, verify: run({ status: "running", finished_at: undefined }) })).toEqual(["running | Staging Verify | on v0.6.2, started just now"]);
  expect(rows({ ...own, verify: run({ status: "queued", finished_at: undefined }) })).toEqual(["queued | Staging Verify | on v0.6.2, started just now"]);
  expect(gateChecks({ ...own, verify: run({ status: "inconclusive" }) })[0]?.tone).toBe("warn");
  expect(rows({ ...own, verify: run({ status: "error" }) })).toEqual(["could not run | Staging Verify | on v0.6.2: no findings, just now"]);
});

test("D281: a Verify run of an earlier build is not the release's result", () => {
  const g = { release: rel, verify_target: "staging", verify: run({ status: "failed", findings: 3 }) };
  expect(verifyOnRelease(g)).toBe(false);
  expect(rows(g)).toEqual(["not run | Staging Verify | on v0.6.2. Last run, on schedule, on an earlier build: failed, 3 findings, just now | muted"]);
  expect(gateChecks(g)[0]?.tone).toBe("outline");
  expect(rows({ release: rel, verify_target: "staging" })).toEqual(["not run | Staging Verify | on v0.6.2: no Verify run yet"]);
  // A control plane before D281 sends no release: its run is taken as the release's.
  expect(verifyOnRelease({ verify_target: "staging", verify: run() })).toBe(true);
  expect(rows({ verify_target: "staging", verify: run() })).toEqual(["passed | Staging Verify | no findings, just now"]);
});

test("D281: stage checks show flags, skipped, missing and unfinished verifications", () => {
  expect(rows({
    release: rel,
    release_stages: [
      staging({ stage: "dev", verification: { passed: true, summary: "not verified" } }),
      staging({ flag_verifications: [{ passed: true, summary: "ok", flag_state: "off" }, { passed: false, inconclusive: true, summary: "timed out", flag_state: "on" }] }),
      staging({ stage: "qa" }),
      staging({ stage: "perf", status: "in_progress" }),
      staging({ stage: "edge", status: "rolled_back", reason: "health check failed" }),
    ],
  })).toEqual([
    "skipped | Dev checks | the stage has nothing to verify it",
    "passed | Staging checks (flags off) | ok",
    "inconclusive | Staging checks (flags on) | timed out",
    "not run | Qa checks | deployed, no verification recorded",
    "running | Perf checks | in progress",
    "rolled back | Edge checks | health check failed",
  ]);
  expect(releaseLabel({ sha: "0123456789abcdef" })).toBe("0123456");
});
