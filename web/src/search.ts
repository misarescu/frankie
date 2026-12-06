// The search params of each route (D141), parsed from whatever the URL holds:
// an unknown value is dropped, so a hand-edited URL shows the default instead
// of breaking the page. The router passes these as validateSearch.

import type { ApprovalKind, BoardView, IssueTab, RunsFilter } from "./paths";

type Raw = Record<string, unknown>;

const oneOf = <T extends string>(v: unknown, allowed: readonly T[]): T | undefined =>
  typeof v === "string" && (allowed as readonly string[]).includes(v) ? (v as T) : undefined;

export type BoardSearch = { view?: BoardView; finished?: 1 };
export const boardSearch = (s: Raw): BoardSearch => ({
  view: oneOf(s.view, ["list", "graph"] as const),
  finished: s.finished === 1 || s.finished === "1" || s.finished === true ? 1 : undefined,
});

export type RunsSearch = { status?: RunsFilter };
export const runsSearch = (s: Raw): RunsSearch => ({ status: oneOf(s.status, ["active", "failed"] as const) });

export type IssueSearch = { tab?: IssueTab };
export const issueSearch = (s: Raw): IssueSearch => ({ tab: oneOf(s.tab, ["overview", "runs", "issues", "activity"] as const) });

// The workflow or role the editor shows (M14, D169); a role wins when both are
// named. The visual view is the default; `view=code` is the code view, with the
// `.factory/` file it has open, and `step` is the step selected in the flow (D171).
// `repo` is the project's repository whose `.factory/` it edits (M15.1); none is the primary.
export type WorkflowsSearch = { workflow?: string; role?: string; view?: "code"; step?: string; file?: string; repo?: string };
const repoName = (v: unknown): string | undefined => (typeof v === "string" && v.length <= 200 && /^[A-Za-z0-9._-]+(\/[A-Za-z0-9._-]+)+$/.test(v) && !v.split("/").some((p) => p === "." || p === "..") ? v : undefined);
const name = (v: unknown): string | undefined => (typeof v === "string" && /^[a-z][a-z0-9-]{0,39}$/.test(v) ? v : undefined);
const factoryFile = (v: unknown): string | undefined =>
  typeof v === "string" && v.length <= 200 && /^\.factory\/(workflows|roles)\/[A-Za-z0-9._/-]+$/.test(v) && !v.includes("..") ? v : undefined;
export const workflowsSearch = (s: Raw): WorkflowsSearch => {
  const role = name(s.role);
  const code = s.view === "code";
  return {
    ...(role ? { role } : { workflow: name(s.workflow) }),
    view: code ? "code" : undefined,
    step: code ? undefined : name(s.step),
    file: code ? factoryFile(s.file) : undefined,
    repo: repoName(s.repo),
  };
};

export type RunSearch = { step?: string };
export const runSearch = (s: Raw): RunSearch => ({
  step: typeof s.step === "string" && s.step !== "" ? s.step : typeof s.step === "number" ? String(s.step) : undefined,
});

export type ApprovalsSearch = { kind?: ApprovalKind };
export const approvalsSearch = (s: Raw): ApprovalsSearch => ({ kind: oneOf(s.kind, ["gate", "question", "spec", "plan", "triage"] as const) });

export type LoginSearch = { next?: string; error?: string };
export const loginSearch = (s: Raw): LoginSearch => ({
  next: typeof s.next === "string" && s.next !== "" ? s.next : undefined,
  error: typeof s.error === "string" && s.error !== "" ? s.error : undefined,
});

// TrackersSearch is what the OAuth round trip returns with (D232).
export type TrackersSearch = { connected?: string; error?: string };
export const trackersSearch = (s: Raw): TrackersSearch => ({
  connected: typeof s.connected === "string" && s.connected !== "" ? s.connected : undefined,
  error: typeof s.error === "string" && s.error !== "" ? s.error : undefined,
});

export type AccountSearch = { linked?: string; error?: string };
export const accountSearch = (s: Raw): AccountSearch => ({
  linked: typeof s.linked === "string" && s.linked !== "" ? s.linked : undefined,
  error: typeof s.error === "string" && s.error !== "" ? s.error : undefined,
});
