import { expect, test } from "bun:test";
import {
  canRunNow, evidenceOf, fileSize, findingsWords, isImage, issueLink, journeyCounts, mapWords, plural, proofEvidenceHref, proofEvidenceURL, proofIsImage, proofStatus,
  proofSummary, proofTally, proofWords, runVerdict, scheduleWords, shownFindings, startVerifyMap, startVerifyRun, startsWords, triggerWords, verifyWords,
  type Evidence, type FindingRow, type Proof, type VerifyReport, type VerifyRun,
} from "./verify";

const run = (over: Partial<VerifyRun> = {}): VerifyRun => ({
  id: "v1", project: "gc", target: "staging", trigger: "schedule", status: "passed", summary: "", findings: 0, evidence: 0, cost_usd: 0, budget_usd: 3,
  created_at: "2026-12-05T03:00:00Z", ...over,
});

test("M20: a cron schedule reads as people say it", () => {
  expect(scheduleWords("0 3 * * *")).toBe("every day at 03:00 UTC");
  expect(scheduleWords("30 6 * * 1")).toBe("every Monday at 06:30 UTC");
  expect(scheduleWords("0 6 * * 7")).toBe("every Sunday at 06:00 UTC");
  expect(scheduleWords("0 9 * * 1-5")).toBe("weekdays at 09:00 UTC");
  expect(scheduleWords("*/30 * * * *")).toBe("every 30 minutes");
  expect(scheduleWords("0 * * * *")).toBe("every hour");
  expect(scheduleWords("15 */6 * * *")).toBe("every 6 hours");
  expect(scheduleWords("0 4 15 * *")).toBe("on day 15 of each month at 04:00 UTC");
  expect(scheduleWords("0 4 1,15 * *")).toBe("0 4 1,15 * * (cron, UTC)");
  expect(scheduleWords("nonsense")).toBe("nonsense");
});

test("M20: what starts a target's runs is said in a line", () => {
  expect(startsWords({ schedule: "0 3 * * *", after_release: true, on_demand: true })).toBe("every day at 03:00 UTC, after a release passes the stage, when a person asks");
  expect(startsWords({ after_release: false, on_demand: false })).toBe("never");
  expect(startsWords({ after_release: true, on_demand: false })).toBe("after a release passes the stage");
});

test("M20: a run says why it started and how it ended", () => {
  expect(triggerWords(run())).toBe("on schedule");
  expect(triggerWords(run({ trigger: "on-demand", requested_by: "mihai" }))).toBe("started by mihai");
  expect(triggerWords(run({ trigger: "on-demand" }))).toBe("on demand");
  expect(triggerWords(run({ trigger: "release", release: { id: "r", version: "v0.2.0", sha: "abcdef0123" } }))).toBe("after release v0.2.0");
  expect(triggerWords(run({ trigger: "release", release: { id: "r", sha: "abcdef0123" } }))).toBe("after release abcdef0");
  expect(triggerWords(run({ trigger: "prove" }))).toBe("proving the feature map");
  expect(verifyWords("error")).toBe("could not run");
  expect(verifyWords("failed")).toBe("failed");
  expect(findingsWords(0)).toBe("no findings");
  expect(findingsWords(1)).toBe("1 finding");
  expect(findingsWords(4)).toBe("4 findings");
  expect(plural(1, "feature")).toBe("1 feature");
  expect(runVerdict(run({ status: "running" }))).toBe("running");
  expect(runVerdict(run({ status: "queued" }))).toBe("waiting to start");
  expect(runVerdict(run({ status: "failed", findings: 2 }))).toBe("failed, 2 findings");
});

test("M20: the feature map's state", () => {
  expect(mapWords({ present: false, features: 0 })).toBe("No feature map yet");
  expect(mapWords({ present: true, features: 1, base_sha: "0123456789abcdef" })).toBe("1 feature described at 0123456");
  expect(mapWords({ present: true, features: 12 })).toBe("12 features described");
});

const shot = (id: string, over: Partial<Evidence> = {}): Evidence => ({ id, kind: "screenshot", content_type: "image/png", size_bytes: 2048, caption: "", created_at: "", url: `/api/verify/evidence/${id}`, ...over });

test("M20: evidence tells images from files and sizes read plainly", () => {
  expect(isImage(shot("e1"))).toBe(true);
  expect(isImage(shot("e2", { content_type: "application/json" }))).toBe(false);
  expect(fileSize(900)).toBe("900 B");
  expect(fileSize(2048)).toBe("2.0 KB");
  expect(fileSize(300 * 1024)).toBe("300 KB");
  expect(fileSize(5 * 1024 * 1024)).toBe("5.0 MB");
});

const report: VerifyReport = {
  journeys: [
    { feature: "search", journey: "find a book", status: "failed" },
    { feature: "shelves", journey: "add a shelf", status: "passed" },
    { feature: "shelves", journey: "rename a shelf", status: "passed" },
    { feature: "login", journey: "sign out", status: "inconclusive" },
  ],
  findings: [
    { fingerprint: "a", title: "Search finds nothing", feature: "search", journey: "find a book", steps: ["open"], expected: "Dune", actual: "none", evidence: ["e2", "gone", "e1"], severity: "high" },
    { fingerprint: "b", title: "Cover overlaps", feature: "shelves", journey: "add a shelf", steps: [], expected: "x", actual: "y", severity: "low" },
  ],
  uncovered: [],
  summary: "",
};

test("M20: report findings pair with what the run did with each", () => {
  const rows: FindingRow[] = [{ fingerprint: "a", title: "Search finds nothing", action: "opened", issue_key: "gc-9" }, { fingerprint: "z", title: "Old", action: "commented" }];
  const got = shownFindings(report, rows);
  expect(got.map((g) => [g.fingerprint, g.finding?.severity, g.row?.action])).toEqual([["a", "high", "opened"], ["b", "low", undefined], ["z", undefined, "commented"]]);
  expect(shownFindings(null, [])).toEqual([]);
  expect(shownFindings(null, rows).map((g) => g.title)).toEqual(["Search finds nothing", "Old"]);
});

test("M20: a finding cites its evidence in order, leaving out files that are gone", () => {
  const all = [shot("e1"), shot("e2")];
  expect(evidenceOf(report.findings[0], all).map((e) => e.id)).toEqual(["e2", "e1"]);
  expect(evidenceOf(report.findings[1], all)).toEqual([]);
  expect(evidenceOf(undefined, all)).toEqual([]);
});

test("M20: a finding's issue links to Frankie's page, else the tracker's address", () => {
  expect(issueLink({ issue_key: "gc-9", issue_ref: "https://github.com/a/b/issues/9" })).toEqual({ kind: "issue", key: "gc-9" });
  expect(issueLink({ issue_ref: "https://github.com/a/b/issues/9" })).toEqual({ kind: "external", href: "https://github.com/a/b/issues/9", label: "github.com/a/b/issues/9" });
  expect(issueLink({ issue_ref: "GC-9" })).toBeUndefined();
  expect(issueLink(undefined)).toBeUndefined();
  expect(issueLink({})).toBeUndefined();
});

test("M20: a report's journeys are counted by how they ended", () => {
  expect(journeyCounts(report)).toEqual({ passed: 2, failed: 1, inconclusive: 1 });
  expect(journeyCounts(null)).toEqual({ passed: 0, failed: 0, inconclusive: 0 });
});

const proof = (over: Partial<Proof> = {}): Proof => ({ status: "verified", notes: "", steps: [], verify_run_id: "v1", evidence: [], ...over });

test("D286: a proof reads in words, and a missing one is not verified", () => {
  expect(proofStatus(undefined)).toBe("not-verified");
  expect(proofStatus(null)).toBe("not-verified");
  expect(proofStatus(proof({ status: "failed" }))).toBe("failed");
  expect(proofWords("verified")).toBe("verified");
  expect(proofWords("inconclusive")).toBe("inconclusive");
  expect(proofWords("not-verifiable")).toBe("not verifiable");
  expect(proofWords("not-verified")).toBe("not verified");
});

test("D286: a proof's evidence links to its bytes and its run fragment", () => {
  expect(proofIsImage({ kind: "screenshot" })).toBe(true);
  expect(proofIsImage({ kind: "response" })).toBe(false);
  expect(proofEvidenceURL("e1")).toBe("/api/verify/evidence/e1");
  expect(proofEvidenceHref("v1", "e1")).toBe("/verify-runs/v1#evidence-e1");
});

test("D286: a release's issues are summarized as N of M verified", () => {
  const proofs = [proof({ status: "verified" }), proof({ status: "failed" }), proof({ status: "not-verifiable" }), undefined, null];
  expect(proofTally(proofs)).toEqual({ verified: 1, failed: 1, inconclusive: 0, notVerifiable: 1, notVerified: 2, total: 5 });
  expect(proofSummary(proofs)).toBe("1 of 5 verified");
  expect(proofSummary([])).toBe("0 of 0 verified");
  expect(proofSummary([proof({ status: "verified" }), proof({ status: "verified" })])).toBe("2 of 2 verified");
});

test("M20: a target runs on demand unless one of its runs is going", () => {
  expect(canRunNow({ on_demand: true })).toBe(true);
  expect(canRunNow({ on_demand: false })).toBe(false);
  expect(canRunNow({ on_demand: true, latest: run({ status: "running" }) })).toBe(false);
  expect(canRunNow({ on_demand: true, latest: run({ status: "queued" }) })).toBe(false);
  expect(canRunNow({ on_demand: true, latest: run({ status: "failed" }) })).toBe(true);
});

test("M20: starting a run posts the target and answers with the run", async () => {
  let seen: { url: string; body: string } | undefined;
  const ok = (async (url: string, init?: RequestInit) => { seen = { url, body: String(init?.body) }; return new Response('{"id":"v9"}', { status: 202 }); }) as unknown as typeof fetch;
  expect(await startVerifyRun(ok, "gc", "staging")).toEqual({ id: "v9" });
  expect(seen).toEqual({ url: "/api/projects/gc/verify/runs", body: '{"target":"staging"}' });
  const busy = (async () => new Response("a run of staging is active\n", { status: 409 })) as unknown as typeof fetch;
  expect((await startVerifyRun(busy, "gc", "staging").catch((e: Error) => e) as Error).message).toBe("a run of staging is active");
});

test("M20: asking for the feature map posts the kind and answers with the issue", async () => {
  let seen: { url: string; body: string } | undefined;
  const ok = (async (url: string, init?: RequestInit) => { seen = { url, body: String(init?.body) }; return new Response('{"key":"gc-12","kind":"map"}', { status: 202 }); }) as unknown as typeof fetch;
  expect(await startVerifyMap(ok, "gc", "map")).toEqual({ key: "gc-12", kind: "map" });
  expect(seen).toEqual({ url: "/api/projects/gc/verify/map", body: '{"kind":"map"}' });
  const open = (async () => new Response("an issue for the feature map is already open: gc-12\n", { status: 409 })) as unknown as typeof fetch;
  expect((await startVerifyMap(open, "gc", "maintain").catch((e: Error) => e) as Error).message).toBe("an issue for the feature map is already open: gc-12");
});
