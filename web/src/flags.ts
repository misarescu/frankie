// Feature flags and project settings (M13, D154, D159): what
// GET /api/projects/{project}/flags and /settings return, the write that changes
// the cleanup days, and the words the pages use for them.

import type { BadgeTone } from "@/components/ui/badge";
import { memberChangeText } from "@/members";
import { sizeChangeText } from "@/sizes";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type RolloutState = "off" | "internal" | "test_pool" | "percentage" | "full";

// One step of a flag's rollout, from the stage it was introduced at (D161).
export type FlagStep = {
  name: "internal" | "test-pool" | "percentage" | "full";
  percentage?: number;
  // A person approves the step in the inbox before it moves the flag.
  approval: boolean;
};

// The human gate a flag's rollout waits at; it is decided in the approvals inbox.
export type FlagGate = {
  step_run_id: string;
  run_id: string;
  // The step the gate asks about: internal, test-pool, percentage-25, full.
  step: string;
  expires_at: string;
};

export type Flag = {
  key: string;
  issue_key: string;
  issue_title: string;
  state: RolloutState;
  // 1 to 99 in the percentage state, else 0.
  percentage: number;
  // When the flag reached full; its cleanup clock starts then (D154).
  at_full_since?: string;
  // Why the rollout waits: a rejected or timed-out step.
  held_reason?: string;
  // The issue that removes the flag once it stayed at full (D163): its key in
  // Frankie, or only the provider's reference until intake synced it.
  cleanup_issue_key?: string;
  cleanup_issue_ref?: string;
  created_at: string;
  updated_at: string;
  steps: FlagStep[];
  // The index of the first step the flag has not reached; steps.length at full.
  next_step: number;
  // A rollout of the flag runs: it waits at the gate or moves the flag.
  rolling?: boolean;
  gate?: FlagGate;
};

export type Flags = {
  // Whether the project turned flags on in .factory/config.yaml.
  enabled: boolean;
  flags: Flag[];
};

export type SettingChange = { setting: string; from: string; to: string; by: string; at: string };

export type ProjectSettings = {
  flagsEnabled: boolean;
  flagCleanupDays: number;
  // The latest changes made in the UI, newest first.
  changes: SettingChange[];
};

export const MAX_CLEANUP_DAYS = 365;

// stateLabel is how a flag's rollout reads: who sees the feature.
export function stateLabel(f: Pick<Flag, "state" | "percentage">): string {
  switch (f.state) {
    case "off": return "Off";
    case "internal": return "Internal users";
    case "test_pool": return "Test pool";
    case "percentage": return `${f.percentage}% of users`;
    case "full": return "Everyone";
  }
}

export function stateTone(state: RolloutState): BadgeTone {
  switch (state) {
    case "off": return "neutral";
    case "full": return "ok";
    default: return "primary";
  }
}

// stepLabel is how a rollout step reads: who it opens the flag to.
export function stepLabel(s: Pick<FlagStep, "name" | "percentage">): string {
  switch (s.name) {
    case "internal": return "Internal users";
    case "test-pool": return "Test pool";
    case "percentage": return `${s.percentage}%`;
    case "full": return "Everyone";
  }
}

export type StepProgress = { label: string; approval: boolean; status: "done" | "waiting" | "next" | "later" };

// rolloutProgress lays a flag's steps out as a progress row: the steps it has
// reached, the one its rollout waits at (waiting, when it has a gate open) or
// moves it to (next), and the ones after.
export function rolloutProgress(f: Pick<Flag, "steps" | "next_step" | "gate" | "rolling">): StepProgress[] {
  return f.steps.map((s, i) => ({
    label: stepLabel(s),
    approval: s.approval,
    status: i < f.next_step ? "done" : i > f.next_step ? "later" : f.gate && f.rolling ? "waiting" : "next",
  }));
}

export type RolloutStatus = "none" | "done" | "waiting" | "running" | "held" | "idle";

// rolloutStatus says where a flag's rollout stands: none (no stage kept with
// the flag), done (at the last step), waiting (a gate is open), running, held
// (stopped with a reason, until a member resumes it) or idle (not started).
export function rolloutStatus(f: Pick<Flag, "steps" | "next_step" | "gate" | "rolling" | "held_reason">): RolloutStatus {
  if (f.steps.length === 0) return "none";
  if (f.next_step >= f.steps.length) return "done";
  if (f.gate) return "waiting";
  if (f.rolling) return "running";
  return f.held_reason ? "held" : "idle";
}

// rolloutValue is how far a flag's rollout got, 0 to 100: the share of its
// steps it has reached; a flag with no rollout steps is 100 at everyone, else 0.
export function rolloutValue(f: Pick<Flag, "steps" | "next_step" | "state">): number {
  if (f.steps.length === 0) return f.state === "full" ? 100 : 0;
  return Math.round((Math.min(f.next_step, f.steps.length) / f.steps.length) * 100);
}

// rolloutRail is how the rollout's rail moves: current flows while the rollout
// goes on, waits at a gate or is held; it rests green at everyone.
export function rolloutRail(f: Pick<Flag, "steps" | "next_step" | "gate" | "rolling" | "held_reason" | "state">): "running" | "done" | "idle" {
  const s = rolloutStatus(f);
  if (s === "done" || (s === "none" && f.state === "full")) return "done";
  if (s === "none" || s === "idle") return "idle";
  return "running";
}

const DAY_MS = 86_400_000;

// cleanupDue says when a flag's cleanup issue opens, as the list words it: "in
// 11 days" while the clock runs, nothing until the flag is at everyone.
export function cleanupDue(f: Pick<Flag, "at_full_since" | "cleanup_issue_key" | "cleanup_issue_ref">, days: number | undefined, now: Date = new Date()): string | undefined {
  if (!f.at_full_since || days === undefined || f.cleanup_issue_key || f.cleanup_issue_ref) return undefined;
  const left = Math.ceil((Date.parse(f.at_full_since) + days * DAY_MS - now.getTime()) / DAY_MS);
  if (left <= 0) return "due now";
  return `in ${left} day${left === 1 ? "" : "s"}`;
}

// canResume: a member may start the rollout again: it is held or never began.
export const canResume = (f: Pick<Flag, "steps" | "next_step" | "gate" | "rolling" | "held_reason">): boolean => {
  const s = rolloutStatus(f);
  return s === "held" || s === "idle";
};

// resumeFlagRollout starts a flag's rollout again, at the step after where the
// flag stands (D161); the control plane answers 409 while a rollout runs.
export async function resumeFlagRollout(fetchFn: Fetch, project: string, key: string): Promise<void> {
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}/flags/${encodeURIComponent(key)}/rollout`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (r.status !== 202) throw new Error((await r.text()).trim() || `status ${r.status}`);
}

export type CleanupIssue = { kind: "issue"; key: string } | { kind: "external"; href: string } | { kind: "none" };

// cleanupIssue says where a flag's cleanup issue is: in Frankie, or only on
// the provider (a link, when its reference is a web address), or not opened yet.
export function cleanupIssue(f: Pick<Flag, "cleanup_issue_key" | "cleanup_issue_ref">): CleanupIssue {
  if (f.cleanup_issue_key) return { kind: "issue", key: f.cleanup_issue_key };
  if (f.cleanup_issue_ref && /^https?:\/\//.test(f.cleanup_issue_ref)) return { kind: "external", href: f.cleanup_issue_ref };
  return { kind: "none" };
}

// parseCleanupDays reads the settings field: a whole number from 0 to 365.
export function parseCleanupDays(text: string): { days: number } | { error: string } {
  const t = text.trim();
  if (!/^\d+$/.test(t)) return { error: "Enter a whole number of days, from 0 to 365." };
  const days = Number(t);
  if (days > MAX_CLEANUP_DAYS) return { error: "At most 365 days." };
  return { days };
}

// cleanupSentence says when a flag's cleanup issue opens.
export function cleanupSentence(days: number): string {
  if (days === 0) return "The cleanup issue opens as soon as a flag reaches everyone.";
  return `The cleanup issue opens when a flag has been at everyone for ${days} ${days === 1 ? "day" : "days"}.`;
}

// changeText words one entry of the settings' history.
export function changeText(c: SettingChange): string {
  const days = (v: string) => `${v} ${v === "1" ? "day" : "days"}`;
  if (c.setting === "flag_cleanup_days") return `Flag cleanup changed from ${days(c.from)} to ${days(c.to)}`;
  if (c.setting === "name") return `Renamed from ${c.from} to ${c.to}`;
  if (c.setting === "repository_linked") return `${c.to} linked`;
  if (c.setting === "repository_unlinked") return `${c.from} unlinked`;
  if (c.setting === "repository_order") return `Repository order changed from ${c.from} to ${c.to}`;
  return sizeChangeText(c.setting, c.from, c.to) ?? memberChangeText(c.setting, c.from, c.to) ?? `${c.setting} changed from ${c.from} to ${c.to}`;
}

// putProjectSettings changes the cleanup days of a project (by its key prefix).
export async function putProjectSettings(fetchFn: Fetch, project: string, flagCleanupDays: number): Promise<ProjectSettings> {
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}/settings`, {
    method: "PUT",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ flagCleanupDays }),
  });
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as ProjectSettings;
}
