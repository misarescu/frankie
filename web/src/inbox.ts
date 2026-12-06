// The approvals inbox (M9): what waits for a person across every project, as
// one list of items of five kinds. An agent is paused until its question is
// answered, so questions come first; then human gates, oldest first; then
// refined specs, the planner's breakdowns (D178) and triage picks (D270). A gate before a release
// stage (D139) belongs to a release, not an issue: the API names it
// release-<sha7>.

import type { Approval } from "./approvals";
import { can, type Me } from "./auth";
import type { RunSummary } from "./events";
import type { ApprovalKind } from "./paths";
import type { PlanInbox } from "./plan";
import type { Question } from "./questions";
import type { ReleaseSummary } from "./releases";
import type { Spec } from "./specs";
import type { TriageInbox } from "./triage";

export type InboxItem =
  | { kind: "question"; id: string; question: Question }
  | { kind: "gate"; id: string; approval: Approval }
  | { kind: "spec"; id: string; spec: Spec }
  | { kind: "plan"; id: string; plan: PlanInbox }
  | { kind: "triage"; id: string; triage: TriageInbox };

const byCreated = <T extends { created_at: string }>(a: T, b: T) => a.created_at.localeCompare(b.created_at);

export function inboxItems(questions: Question[], gates: Approval[], specs: Spec[], plans: PlanInbox[] = [], triage: TriageInbox[] = []): InboxItem[] {
  return [
    ...[...questions].sort(byCreated).map((q): InboxItem => ({ kind: "question", id: q.id, question: q })),
    ...[...gates].sort(byCreated).map((a): InboxItem => ({ kind: "gate", id: a.step_run_id, approval: a })),
    ...specs.map((s): InboxItem => ({ kind: "spec", id: s.key, spec: s })),
    ...plans.map((p): InboxItem => ({ kind: "plan", id: p.key, plan: p })),
    ...triage.map((t): InboxItem => ({ kind: "triage", id: t.key, triage: t })),
  ];
}

export type InboxCounts = Record<ApprovalKind | "all", number>;

export function inboxCounts(items: InboxItem[]): InboxCounts {
  const c: InboxCounts = { all: items.length, gate: 0, question: 0, spec: 0, plan: 0, triage: 0 };
  for (const i of items) c[i.kind]++;
  return c;
}

// ofKind is the inbox filtered by the kind in the URL; every kind when absent.
export const ofKind = (items: InboxItem[], kind?: ApprovalKind): InboxItem[] => (kind ? items.filter((i) => i.kind === kind) : items);

// releaseGateSHA is the short commit a release stage's gate names, or
// undefined for a gate on an issue.
export function releaseGateSHA(a: Pick<Approval, "issue_key">): string | undefined {
  return /^release-([0-9a-f]{7})$/.exec(a.issue_key)?.[1];
}

// previewGateNumber is the change request number a preview check's gate
// names (D158: the API calls it preview-<number>), or undefined for a gate
// on an issue or a release.
export function previewGateNumber(a: Pick<Approval, "issue_key">): number | undefined {
  const n = /^preview-(\d+)$/.exec(a.issue_key)?.[1];
  return n ? Number(n) : undefined;
}

// flagGateKey is the key of the flag a rollout step's gate asks about (D161:
// the API calls it flag-<key>; an issue's key ends in a number and a flag's
// starts with a letter), or undefined for a gate on an issue, a release or a
// change request.
export function flagGateKey(a: Pick<Approval, "issue_key">): string | undefined {
  return /^flag-([a-z][a-z0-9-]*)$/.exec(a.issue_key)?.[1];
}

// canDecideGate says whether the person may decide a gate (D188): a gate on an
// issue's run needs gates.changes in its project, a release's or a flag
// rollout's needs gates.releases there. The API names each gate's project.
export function canDecideGate(me: Pick<Me, "admin" | "projects"> | null | undefined, a: Pick<Approval, "issue_key" | "project">): boolean {
  if (releaseGateSHA(a) || flagGateKey(a)) return can(me, a.project, "gates.releases");
  return can(me, a.project, "gates.changes");
}

// flagStepWords says where a rollout step puts a flag, from its step ID in the
// run (internal, test-pool, percentage-25, full).
export function flagStepWords(step: string): string {
  const pct = /^percentage-(\d+)$/.exec(step)?.[1];
  if (pct) return `${pct}% of users`;
  switch (step) {
    case "internal": return "internal users";
    case "test-pool": return "the test pool";
    case "full": return "everyone";
  }
  return step;
}

// releaseOf finds the release a gate belongs to: the release its run belongs
// to when the run is in the recent runs, else the release whose commit and
// repository the gate names.
export function releaseOf(
  a: Pick<Approval, "run_id" | "issue_key" | "issue_title">,
  runs: Pick<RunSummary, "ID" | "ReleaseID">[],
  releases: Pick<ReleaseSummary, "id" | "sha" | "repo">[],
): string | undefined {
  const sha = releaseGateSHA(a);
  if (!sha) return undefined;
  const run = runs.find((r) => r.ID === a.run_id);
  if (run?.ReleaseID) return run.ReleaseID;
  return releases.find((r) => r.sha.startsWith(sha) && a.issue_title.endsWith(` of ${r.repo}`))?.id;
}

// isProtected: the gate holds a change to protected paths (invariant 6).
export const isProtected = (a: Pick<Approval, "reason">): boolean => /^protected paths/i.test(a.reason);

// gateTitle says what a gate asks, in a line.
export function gateTitle(a: Pick<Approval, "issue_key" | "issue_title" | "step" | "reason">, releaseName?: string): string {
  if (previewGateNumber(a) !== undefined) return `Check ${a.issue_title} in a preview`;
  const flag = flagGateKey(a);
  if (flag) return `Roll ${flag} out to ${flagStepWords(a.step)}`;
  const sha = releaseGateSHA(a);
  if (sha) return `Deploy ${releaseName ?? sha} to ${a.step}`;
  if (isProtected(a)) return `Protected paths changed in ${a.issue_key}`;
  return `The ${a.step} gate of ${a.issue_key}`;
}

const emptyText: Record<ApprovalKind | "all", { title: string; body: string }> = {
  all: { title: "Nothing waits for you", body: "Human gates, agents' questions, refined specs and plans show up here, and as a count in the sidebar." },
  gate: { title: "No gates wait for a decision", body: "A run stops at a human gate (protected changes, a merge approval, a bug-fix decision, a release stage, a preview check or a flag rollout step) and waits here." },
  question: { title: "No agent waits for an answer", body: "An agent that asks with the ask-human tool pauses until someone answers here." },
  spec: { title: "No refined spec waits for approval", body: "With spec approval required, the refiner's spec of an issue waits here before the issue runs." },
  plan: { title: "No plan waits for approval", body: "Plan an epic, or plan from an idea on the board: the planner's breakdown into stories and tasks waits here, to edit, approve or send back, before any issue is written." },
  triage: { title: "No workflow pick waits for confirmation", body: "With `triage: confirm` in .factory/config.yaml, the workflow triage picks for an issue waits here to be confirmed or changed before the issue runs." },
};

// emptyInbox is what an empty inbox (or one kind of it) says.
export const emptyInbox = (kind?: ApprovalKind) => emptyText[kind ?? "all"];
