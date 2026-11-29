// Feature flags and project settings (M13, D154, D159): what
// GET /api/projects/{project}/flags and /settings return, the write that changes
// the cleanup days, and the words the pages use for them.

import type { BadgeTone } from "@/components/ui/badge";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type RolloutState = "off" | "internal" | "test_pool" | "percentage" | "full";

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
  return `${c.setting} changed from ${c.from} to ${c.to}`;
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
