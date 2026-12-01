// Releases (D114, D129, D130): what GET /api/releases and
// GET /api/releases/{id} return, and how the releases page names them.

import { shortSHA } from "./format";

export type StageStatus = { stage: string; status: string };

// ReleaseCommit is the commit of one repository a release records (D180).
export type ReleaseCommit = { repo: string; sha: string; primary: boolean };

export type ReleaseSummary = {
  id: string;
  // The primary repository's commit; commits has every repository's.
  repo: string;
  sha: string;
  commits?: ReleaseCommit[];
  status: string;
  reason?: string;
  version?: string;
  bump?: string;
  issues: string[];
  stages: StageStatus[];
  created_at: string;
  finished_at?: string;
};

export type TestFailure = { test: string; issueKeys?: string[]; message?: string };

export type Verification = {
  passed: boolean;
  inconclusive?: boolean;
  summary: string;
  failures?: TestFailure[];
  // The state the release's feature flags were in while the suite ran (D162).
  flag_state?: "off" | "on";
};

export type Deployment = {
  stage: string;
  driver: string;
  status: string;
  reason?: string;
  // The repositories of the release's commits the stage's driver did not
  // deploy (D180); not an error.
  not_deployed?: string[];
  verification?: Verification;
  // How the verification of each flag state ended, in the order they ran (D162).
  flag_verifications?: Verification[];
  started_at?: string;
  finished_at?: string;
};

export type ReleaseIssue = { key: string; type: string; title: string; status: string };

export type ReleaseRun = { id: string; status: string; steps: string[]; cost_usd: number; created_at: string };

export type ReleaseDetail = ReleaseSummary & {
  project: string;
  notes?: string;
  notes_source?: string;
  provider_release_url?: string;
  publish_error?: string;
  bug_issue_ref?: string;
  issue_details: ReleaseIssue[];
  deployments: Deployment[];
  runs: ReleaseRun[];
  cost_usd: number;
};

// releaseName is the release's version once it has one, else its commit.
export const releaseName = (r: { version?: string; sha: string }): string => r.version || shortSHA(r.sha);

// repoCommits is the commit of each repository a release records, the primary's
// first. A release from before D180 records the primary's alone.
export function repoCommits(r: Pick<ReleaseSummary, "repo" | "sha" | "commits">): ReleaseCommit[] {
  const all = r.commits && r.commits.length > 0 ? r.commits : [{ repo: r.repo, sha: r.sha, primary: true }];
  return [...all.filter((c) => c.primary), ...all.filter((c) => !c.primary)];
}

// repositoriesText says how many repositories a release spans; empty for one.
export function repositoriesText(r: Pick<ReleaseSummary, "repo" | "sha" | "commits">): string {
  const n = repoCommits(r).length;
  return n > 1 ? `${n} repositories` : "";
}

// notDeployedText says which repositories a stage left alone; empty when it
// deployed them all.
export function notDeployedText(d: Pick<Deployment, "not_deployed">): string {
  const repos = d.not_deployed ?? [];
  return repos.length > 0 ? `${repos.join(", ")} not deployed by this stage` : "";
}

// verificationText says how a stage's verification ended, in a line; empty
// when the deployment has none (not verified yet, or before D130).
export function verificationText(v: Verification | undefined): string {
  if (!v) return "";
  if (v.passed) return v.summary;
  if (v.inconclusive) return `could not judge the release: ${v.summary}`;
  return v.summary || "failed";
}

// flagStateText names the flag state a verification ran in (D162); empty
// for a release without flags.
export function flagStateText(v: Verification): string {
  return v.flag_state ? `flags ${v.flag_state}` : "";
}

// verificationsOf is the verifications a deployment shows: one per flag state
// when the release has flags (D162), else its single verification.
export function verificationsOf(d: Pick<Deployment, "verification" | "flag_verifications">): Verification[] {
  if (d.flag_verifications && d.flag_verifications.length > 0) return d.flag_verifications;
  return d.verification ? [d.verification] : [];
}

// A stage without a verify step records a passing verification with this
// summary (internal/workflow/activities/verify_stage.go).
const NOT_VERIFIED = "not verified";

// verificationState is the chip a verification shows; "skipped" for a stage
// that has nothing to verify it, which passed without proving anything.
export function verificationState(v: Verification): "succeeded" | "failed" | "inconclusive" | "skipped" {
  if (v.passed) return v.summary === NOT_VERIFIED ? "skipped" : "succeeded";
  return v.inconclusive ? "inconclusive" : "failed";
}

// notesSourceText says who wrote a release's notes (D129).
export function notesSourceText(source: string | undefined): string {
  switch (source) {
    case "agent":
      return "written by the release agent";
    case "fallback":
      return "the release agent's notes were not available; listed from the issues";
    default:
      return "";
  }
}

// versionText says what became of a release's version (D129): the version,
// why publishing it failed, or why it has none.
export function versionText(r: Pick<ReleaseDetail, "status" | "version" | "provider_release_url" | "publish_error">): string {
  if (r.version) return r.publish_error ? `${r.version}, not published: ${r.publish_error}` : r.version;
  switch (r.status) {
    case "pending":
    case "in_progress":
      return "versioned once every stage passes";
    case "succeeded":
      return r.publish_error ? `not versioned: ${r.publish_error}` : "not versioned";
    default:
      return "no version: its issues are in the next release";
  }
}

// isLive reports whether a release still moves through its stages.
export const isLive = (status: string): boolean => status === "pending" || status === "in_progress";

// pipelineStages is a release's stages as its pipeline shows them: the
// stages its deployments reached, and a stage whose human gate waits (D139),
// which has no deployment until someone approves, as waiting for a person.
export function pipelineStages(stages: StageStatus[], waiting: string[]): StageStatus[] {
  const out = stages.map((s) => (waiting.includes(s.stage) ? { ...s, status: "awaiting_human" } : s));
  for (const w of waiting) if (!out.some((s) => s.stage === w)) out.push({ stage: w, status: "awaiting_human" });
  return out;
}
