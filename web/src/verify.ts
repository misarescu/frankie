// Verify runs (M20, D217, D252): what GET /api/projects/{project}/verify,
// /verify/runs and /api/verify-runs/{id} return, the write that starts a run,
// and the words the Verify pages use for them.

import { ago, shortSHA } from "@/format";
import { paths } from "@/paths";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type VerifyStatus = "queued" | "running" | "passed" | "failed" | "inconclusive" | "error";
export type VerifyTrigger = "schedule" | "release" | "on-demand" | "prove";

// The release a run tested or a gate is for.
export type VerifyRelease = { id: string; version?: string; sha: string };

// A Verify run as the lists show it.
export type VerifyRun = {
  id: string;
  // The key prefix of the project it belongs to.
  project: string;
  target: string;
  trigger: VerifyTrigger;
  status: VerifyStatus;
  summary: string;
  // In the lists, how many findings the report holds and how many files it saved.
  findings: number;
  evidence: number;
  cost_usd: number;
  budget_usd: number;
  release?: VerifyRelease;
  requested_by?: string;
  created_at: string;
  started_at?: string;
  finished_at?: string;
  // The agent run that drove the target, once one started.
  run_id?: string;
};

export type VerifyTarget = {
  name: string;
  stage: string;
  url?: string;
  // Five-field cron, UTC.
  schedule?: string;
  next_run_at?: string;
  after_release: boolean;
  on_demand: boolean;
  budget_usd: number;
  latest?: VerifyRun;
};

export type VerifyMap = {
  present: boolean;
  readme_path?: string;
  features: number;
  base_sha?: string;
};

export type VerifyOverview = {
  configured: boolean;
  targets: VerifyTarget[];
  map: VerifyMap;
  // When verify-maintain checks the map; empty when off.
  maintain_schedule: string;
  // Why the configuration could not be read.
  error?: string;
};

export type JourneyStatus = "passed" | "failed" | "inconclusive";
export type Severity = "low" | "medium" | "high";

export type Journey = { feature: string; journey: string; status: JourneyStatus; notes?: string };

export type ReportFinding = {
  fingerprint: string;
  title: string;
  feature: string;
  journey: string;
  steps: string[];
  expected: string;
  actual: string;
  evidence?: string[];
  severity: Severity;
};

export type Uncovered = { feature: string; reason: string };

// The verifier's verify-report.
export type VerifyReport = {
  journeys: Journey[];
  findings: ReportFinding[];
  uncovered: Uncovered[];
  summary: string;
};

// What the run did with a finding: opened an issue, or commented on the open one.
export type FindingRow = {
  fingerprint: string;
  title: string;
  action: "opened" | "commented";
  issue_key?: string;
  issue_ref?: string;
};

export type Evidence = {
  id: string;
  kind: "screenshot" | "response" | "log" | "other";
  content_type: string;
  size_bytes: number;
  caption: string;
  created_at: string;
  url: string;
};

// ChangeStatus is how a Verify run judged one issue of its release (D286).
// "not-verifiable" is an expected answer for a change with no user-visible
// behavior, not a failure.
export type ChangeStatus = "verified" | "failed" | "inconclusive" | "not-verifiable";

// ProofStatus is how a release issue reads on a page (D286): the run's answer,
// or "not-verified" before any run proved it.
export type ProofStatus = ChangeStatus | "not-verified";

// ProofEvidence is one piece of evidence a proof cites, as the release and
// issue pages carry it: enough to label it and link to its bytes.
export type ProofEvidence = { id: string; caption: string; kind: Evidence["kind"] };

// Proof is one release issue's proof (D286): how its behavior was demonstrated
// on a stage, by which Verify run, with the evidence that shows it.
export type Proof = {
  status: ChangeStatus;
  notes?: string;
  steps?: string[];
  verify_run_id: string;
  evidence: ProofEvidence[];
  // The release version the proof was made in; only an issue page sets it.
  release_version?: string;
};

// VerifyChange is one issue a Verify run proved, as the run's page shows it
// (D286). Its steps are the ones the verifier walked for the issue.
export type VerifyChange = {
  issue: string;
  status: ChangeStatus;
  notes?: string;
  steps: string[];
  evidence: ProofEvidence[];
};

// One run with its report, what it did with each finding, its evidence and the
// proofs it recorded, one per release issue it was given (D286).
export type VerifyRunDetail = Omit<VerifyRun, "findings" | "evidence"> & {
  map_sha?: string;
  report: VerifyReport | null;
  findings: FindingRow[];
  evidence: Evidence[];
  changes: VerifyChange[];
};

export const isActiveVerify = (s: string): boolean => s === "queued" || s === "running";

// verifyWords says a status in a person's words.
export function verifyWords(s: string): string {
  return s === "error" ? "could not run" : s;
}

// triggerWords says why a run started.
export function triggerWords(r: Pick<VerifyRun, "trigger" | "requested_by" | "release">): string {
  switch (r.trigger) {
    case "schedule": return "on schedule";
    case "release": return r.release ? `after release ${r.release.version || shortSHA(r.release.sha)}` : "after a release";
    case "on-demand": return r.requested_by ? `started by ${r.requested_by}` : "on demand";
    case "prove": return "proving the feature map";
  }
}

export const plural = (n: number, one: string, many = `${one}s`): string => `${n} ${n === 1 ? one : many}`;

// findingsWords: "no findings", "1 finding", "3 findings".
export const findingsWords = (n: number): string => (n === 0 ? "no findings" : plural(n, "finding"));

const days = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];

const two = (n: number): string => String(n).padStart(2, "0");

// scheduleWords reads a five-field cron expression (UTC) as people say it for
// the shapes that are common, and gives the expression back for the rest.
export function scheduleWords(spec: string): string {
  const f = spec.trim().split(/\s+/);
  if (f.length !== 5) return spec;
  const [min, hour, dom, mon, dow] = f as [string, string, string, string, string];
  const num = (s: string) => (/^\d+$/.test(s) ? Number(s) : undefined);
  const m = num(min);
  const h = num(hour);
  if (mon === "*" && dom === "*" && dow === "*") {
    const every = /^\*\/(\d+)$/.exec(min)?.[1];
    if (every && hour === "*") return `every ${every} minutes`;
    if (m === 0 && hour === "*") return "every hour";
    const everyH = /^\*\/(\d+)$/.exec(hour)?.[1];
    if (m !== undefined && everyH) return `every ${everyH} hours`;
    if (m !== undefined && h !== undefined) return `every day at ${two(h)}:${two(m)} UTC`;
  }
  if (mon === "*" && dom === "*" && m !== undefined && h !== undefined) {
    if (dow === "1-5") return `weekdays at ${two(h)}:${two(m)} UTC`;
    const d = num(dow === "7" ? "0" : dow);
    if (d !== undefined && d <= 6) return `every ${days[d]} at ${two(h)}:${two(m)} UTC`;
  }
  if (mon === "*" && dow === "*" && m !== undefined && h !== undefined) {
    const d = num(dom);
    if (d !== undefined) return `on day ${d} of each month at ${two(h)}:${two(m)} UTC`;
  }
  return `${spec} (cron, UTC)`;
}

// startsWords lists when a target's runs start, in a line.
export function startsWords(t: Pick<VerifyTarget, "schedule" | "after_release" | "on_demand">): string {
  const parts: string[] = [];
  if (t.schedule) parts.push(scheduleWords(t.schedule));
  if (t.after_release) parts.push("after a release passes the stage");
  if (t.on_demand) parts.push("when a person asks");
  return parts.length ? parts.join(", ") : "never";
}

// mapWords says what the feature map holds.
export function mapWords(m: VerifyMap): string {
  if (!m.present) return "No feature map yet";
  return `${plural(m.features, "feature")} described${m.base_sha ? ` at ${shortSHA(m.base_sha)}` : ""}`;
}

// runVerdict is a run in a line: how it ended and what it found.
export function runVerdict(r: Pick<VerifyRun, "status" | "findings" | "finished_at">): string {
  if (isActiveVerify(r.status)) return r.status === "queued" ? "waiting to start" : "running";
  const when = r.finished_at ? `, ${ago(r.finished_at)}` : "";
  return `${verifyWords(r.status)}, ${findingsWords(r.findings)}${when}`;
}

// evidenceAnchor is the id of a piece of evidence in the page, which a URL's
// fragment names.
export const evidenceAnchor = (id: string): string => `evidence-${id}`;

export const isImage = (e: Pick<Evidence, "content_type">): boolean => e.content_type.startsWith("image/");

// proofStatus is the status a proof shows: its own, or "not-verified" when a
// release issue has no proof yet (D286).
export const proofStatus = (p: Proof | null | undefined): ProofStatus => p?.status ?? "not-verified";

// proofWords says a proof's status in a person's words.
export function proofWords(s: ProofStatus): string {
  switch (s) {
    case "not-verifiable": return "not verifiable";
    case "not-verified": return "not verified";
    default: return s;
  }
}

// proofEvidenceURL is where a piece of proof evidence is served (D249).
export const proofEvidenceURL = (id: string): string => `/api/verify/evidence/${id}`;

// proofIsImage: a proof keeps the evidence kind; a screenshot is the picture.
export const proofIsImage = (e: Pick<ProofEvidence, "kind">): boolean => e.kind === "screenshot";

// proofEvidenceHref is the run-page fragment that names a piece of evidence:
// the proof on a release or issue page opens the run there.
export const proofEvidenceHref = (runID: string, evidenceID: string): string => paths.verifyRun(runID, evidenceAnchor(evidenceID));

// ProofTally counts how a set of release issues was proven (D286).
export type ProofTally = { verified: number; failed: number; inconclusive: number; notVerifiable: number; notVerified: number; total: number };

// proofTally counts the proofs of the issues a release holds. A missing proof
// counts as not verified.
export function proofTally(proofs: readonly (Proof | null | undefined)[]): ProofTally {
  const t: ProofTally = { verified: 0, failed: 0, inconclusive: 0, notVerifiable: 0, notVerified: 0, total: proofs.length };
  for (const p of proofs) {
    if (!p) t.notVerified++;
    else if (p.status === "not-verifiable") t.notVerifiable++;
    else t[p.status]++;
  }
  return t;
}

// proofSummary says how many of a release's issues are verified: "2 of 3 verified".
export function proofSummary(proofs: readonly (Proof | null | undefined)[]): string {
  const t = proofTally(proofs);
  return `${t.verified} of ${t.total} verified`;
}

// fileSize writes a size in bytes as people read it.
export function fileSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

// A finding of the report together with what the run did with it.
export type ShownFinding = { finding: ReportFinding | undefined; row: FindingRow | undefined; fingerprint: string; title: string };

// shownFindings pairs the report's findings with the rows of what the run did
// with each, by fingerprint. A row without a report finding (the report is not
// stored yet) and a finding without a row (not filed yet) both show.
export function shownFindings(report: VerifyReport | null, rows: FindingRow[]): ShownFinding[] {
  const byFp = new Map(rows.map((r) => [r.fingerprint, r]));
  const out: ShownFinding[] = (report?.findings ?? []).map((f) => ({ finding: f, row: byFp.get(f.fingerprint), fingerprint: f.fingerprint, title: f.title }));
  const seen = new Set(out.map((o) => o.fingerprint));
  for (const r of rows) if (!seen.has(r.fingerprint)) out.push({ finding: undefined, row: r, fingerprint: r.fingerprint, title: r.title });
  return out;
}

// evidenceOf lists the evidence a finding cites, in the order it cites it.
// An id the run has no file for is left out.
export function evidenceOf(finding: Pick<ReportFinding, "evidence"> | undefined, all: Evidence[]): Evidence[] {
  const byID = new Map(all.map((e) => [e.id, e]));
  return (finding?.evidence ?? []).flatMap((id) => byID.get(id) ?? []);
}

// issueHref is where a finding's issue is: Frankie's page for it once synced,
// else the tracker's address when its reference is one.
export function issueLink(row: Pick<FindingRow, "issue_key" | "issue_ref"> | undefined): { kind: "issue"; key: string } | { kind: "external"; href: string; label: string } | undefined {
  if (!row) return undefined;
  if (row.issue_key) return { kind: "issue", key: row.issue_key };
  if (row.issue_ref && /^https?:\/\//.test(row.issue_ref)) return { kind: "external", href: row.issue_ref, label: row.issue_ref.replace(/^https?:\/\/(www\.)?/, "") };
  return undefined;
}

// journeyCounts is how the journeys of a report ended, for the run's header.
export function journeyCounts(r: VerifyReport | null): { passed: number; failed: number; inconclusive: number } {
  const c = { passed: 0, failed: 0, inconclusive: 0 };
  for (const j of r?.journeys ?? []) c[j.status]++;
  return c;
}

// startVerifyRun asks the control plane to run a target now (D250). It answers
// 202 with the new run's id; 409 while a run of the target is active and 400
// for a target that does not take on-demand runs.
export async function startVerifyRun(fetchFn: Fetch, project: string, target: string): Promise<{ id: string }> {
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}/verify/runs`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ target }),
  });
  if (r.status !== 202) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as { id: string };
}

// startVerifyMap asks the control plane to write the issue that makes the
// feature map ("map") or brings it up to date ("maintain"), and to start it
// (D251). It answers 202 with the issue's key; 409 says why not.
export async function startVerifyMap(fetchFn: Fetch, project: string, kind: "map" | "maintain"): Promise<{ key: string; kind: string }> {
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}/verify/map`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ kind }),
  });
  if (r.status !== 202) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as { key: string; kind: string };
}

// canRunNow: the target takes on-demand runs and none of its runs is going.
export function canRunNow(t: Pick<VerifyTarget, "on_demand" | "latest">): boolean {
  return t.on_demand && !(t.latest && isActiveVerify(t.latest.status));
}
