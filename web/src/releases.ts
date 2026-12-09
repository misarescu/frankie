// Releases (D114, D129, D130): what GET /api/releases and
// GET /api/releases/{id} return, and how the releases page names them.

import type { Approval } from "./approvals";
import { shortSHA } from "./format";
import type { Proof } from "./verify";

// A stage belongs to the repository that declares it and deploys that
// repository's commit (D185); empty before it, which means the primary's.
export type StageStatus = { stage: string; status: string; repo?: string };

// ProofCounts is how many of a release's issues a Verify run proved verified
// (D286), for the releases list.
export type ProofCounts = { verified: number; total: number };

// ReleaseCommit is the commit of one repository a release records (D180).
export type ReleaseCommit = { repo: string; sha: string; primary: boolean };

// ReleaseVersion is what one repository of a release got (D186): the bump
// and version, and in a release's detail the notes and the provider release.
// A repository with no change since its last version has none.
export type ReleaseVersion = {
  repo: string;
  sha: string;
  primary: boolean;
  version?: string;
  bump?: string;
  notes?: string;
  notes_source?: string;
  provider_release_url?: string;
  publish_error?: string;
};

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
  // The primary's version and bump above; every repository's here.
  versions?: ReleaseVersion[];
  issues: string[];
  // Proofs is how many of its issues a Verify run proved verified (D286).
  proofs?: ProofCounts;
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
  // The repository that declares the stage and whose commit it deploys (D185).
  repo?: string;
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

export type ReleaseIssue = {
  key: string;
  type: string;
  title: string;
  status: string;
  // How a Verify run proved the issue on a stage (D286); null until one did.
  proof?: Proof | null;
};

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

// repoShortName is a repository without its owner.
export const repoShortName = (repo: string): string => repo.split("/").pop() || repo;

const versionLabel = (v: ReleaseVersion): string => `${repoShortName(v.repo)} ${v.version}`;

// releaseTitle names a release by the primary's version, else by the versions
// the other repositories got, else by its commit (D186).
export function releaseTitle(r: Pick<ReleaseSummary, "version" | "sha" | "versions">): string {
  if (r.version) return r.version;
  const given = (r.versions ?? []).filter((v) => v.version);
  return given.length > 0 ? given.map(versionLabel).join(", ") : shortSHA(r.sha);
}

// otherVersions are the versions the repositories other than the primary got,
// which a release named by the primary's own version lists beside it.
export const otherVersions = (r: Pick<ReleaseSummary, "versions">): string[] =>
  (r.versions ?? []).filter((v) => !v.primary && v.version).map(versionLabel);

// unchangedRepos are the repositories of a release that got no version while
// another did: nothing changed in them since their last version (D186).
export function unchangedRepos(r: Pick<ReleaseSummary, "repo" | "sha" | "commits" | "versions">): string[] {
  const versions = r.versions ?? [];
  if (versions.length === 0) return [];
  return repoCommits(r).filter((c) => !versions.some((v) => v.repo === c.repo)).map((c) => c.repo);
}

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

// proofsText summarizes a release row's proofs (D286): "N of M verified".
// Empty when the release has no issues or the control plane sends no counts.
export const proofsText = (r: Pick<ReleaseSummary, "proofs">): string => {
  const p = r.proofs;
  return p && p.total > 0 ? `${p.verified} of ${p.total} verified` : "";
};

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

// releaseGate is the human gate that holds a release before a stage (D139), if
// one waits: the inbox's gate whose subject is a release and whose commit is
// the release's. The list of releases carries no run ids to match on.
export function releaseGate(r: Pick<ReleaseSummary, "sha" | "commits">, gates: Pick<Approval, "issue_key" | "commit_sha" | "step">[]): { step: string } | undefined {
  const shas = new Set([r.sha, ...(r.commits ?? []).map((c) => c.sha)]);
  return gates.find((g) => g.issue_key.startsWith("release-") && !!g.commit_sha && shas.has(g.commit_sha));
}

// NoteLine is a line of release notes: a bullet or a paragraph.
export type NoteLine = { bullet: boolean; text: string };

// notesLines splits release notes into bullets (lines starting with "- ", "* "
// or "• ") and paragraphs, dropping blank lines.
export function notesLines(notes: string): NoteLine[] {
  return notes.split("\n").map((l) => l.trim()).filter((l) => l !== "").map((l) => {
    const m = /^(?:[-*•]\s+)(.*)$/.exec(l);
    return m ? { bullet: true, text: m[1] ?? "" } : { bullet: false, text: l };
  });
}
