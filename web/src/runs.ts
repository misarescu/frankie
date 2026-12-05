// The runs page (M9): a project's runs from the global run list, newest
// first, and its filters.

import type { RunSummary } from "./events";
import { keyPrefix } from "./issues";
import type { RunsFilter } from "./paths";

// projectRuns keeps the runs of a project: those of its issues (by key
// prefix), the release agent's runs of its releases and the preview checks
// of its repository's change requests (D158) and the agent runs of its Verify
// runs (M20, D252), newest first.
export function projectRuns(runs: RunSummary[], keyPrefixOf: string, releaseIDs: ReadonlySet<string>, repo = "", verifyRunIDs: ReadonlySet<string> = new Set()): RunSummary[] {
  return runs
    .filter((r) => (r.ReleaseID ? releaseIDs.has(r.ReleaseID)
      : r.VerifyRunID ? verifyRunIDs.has(r.VerifyRunID)
      : r.PreviewCheckID ? !!repo && r.PreviewCheckRepo === repo : keyPrefix(r.IssueKey) === keyPrefixOf))
    .sort((a, b) => Date.parse(b.CreatedAt) - Date.parse(a.CreatedAt));
}

// A run is active while it is pending or running; it ends succeeded, failed
// or canceled.
export const isActiveRun = (status: string): boolean => status === "pending" || status === "running";

// previewCheckName names the change request a preview check run checks:
// owner/name#7.
export const previewCheckName = (r: Pick<RunSummary, "PreviewCheckRepo" | "PreviewCheckNumber">): string =>
  `${r.PreviewCheckRepo ?? ""}#${r.PreviewCheckNumber ?? 0}`;

export const filterRuns =(runs: RunSummary[], f: RunsFilter | undefined): RunSummary[] =>
  f === "active" ? runs.filter((r) => isActiveRun(r.Status)) : f === "failed" ? runs.filter((r) => r.Status === "failed") : runs;
