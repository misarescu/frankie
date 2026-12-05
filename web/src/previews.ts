// Preview environments (M20.1, D219, D264): what GET /api/projects/{project}/previews
// and an issue's `previews` return, the writes that extend and remove one, and
// the words the pages use for them.

import type { BadgeTone } from "@/components/ui/badge";
import type { Confirmation } from "@/connections";

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type PreviewStatus = "queued" | "deploying" | "ready" | "failed" | "removing" | "removed";

export type PreviewEntry = { name: string; url: string; repo: string };
export type PreviewHead = { repo: string; number?: number; sha: string; base?: boolean; deployed: boolean };
export type PreviewChangeRequest = { repo: string; number: number; url?: string };

export type Preview = {
  key: string;
  status: PreviewStatus;
  entries: PreviewEntry[];
  heads: PreviewHead[];
  change_requests: PreviewChangeRequest[];
  last_push_at: string;
  expires_at: string;
  queued_at?: string;
  // 1 for the preview that gets the next free place, only while queued.
  queue_position?: number;
  error?: string;
  remove_reason?: string;
  removed_at?: string;
};

export type Previews = {
  previews: Preview[];
  // How long an extension lasts, from now.
  ttl_seconds: number;
};

export const statusLabel: Record<PreviewStatus, string> = {
  queued: "queued",
  deploying: "deploying",
  ready: "ready",
  failed: "failed",
  removing: "removing",
  removed: "removed",
};

export const statusTone: Record<PreviewStatus, BadgeTone> = {
  queued: "neutral",
  deploying: "primary",
  ready: "ok",
  failed: "bad",
  removing: "warn",
  removed: "outline",
};

const reasonWords: Record<string, string> = {
  merged: "its change request merged",
  closed: "its change request closed",
  ttl: "it expired",
  evicted: "a person removed it",
  config: "the project no longer deploys it",
};

export const removeReason = (r?: string): string => (r ? (reasonWords[r] ?? r) : "");

// live: the preview exists (not removed) and is not on its way out.
export const isLive = (p: Pick<Preview, "status">): boolean => p.status !== "removed" && p.status !== "removing";

// canAct: it can be extended or removed by a person.
export const canExtend = (p: Pick<Preview, "status">): boolean => isLive(p);
export const canRemove = (p: Pick<Preview, "status">): boolean => p.status !== "removed" && p.status !== "removing";

// The split the page shows: previews that hold a place, the queue by position,
// and the removed ones.
export function groupPreviews(all: Preview[]): { active: Preview[]; queued: Preview[]; removed: Preview[] } {
  const queued = all.filter((p) => p.status === "queued").sort((a, b) => (a.queue_position ?? 0) - (b.queue_position ?? 0));
  const active = all.filter((p) => p.status !== "queued" && p.status !== "removed");
  const removed = all.filter((p) => p.status === "removed");
  return { active, queued, removed };
}

// oldestPreview is the preview that holds a place and was pushed longest ago: the
// one "Remove oldest" takes down to let the queue move.
export function oldestPreview(all: Preview[]): Preview | undefined {
  return groupPreviews(all).active
    .filter(canRemove)
    .sort((a, b) => Date.parse(a.last_push_at) - Date.parse(b.last_push_at))[0];
}

// expiresIn says how long a preview has left: "2 d 4 h", "35 min", "expired".
export function expiresIn(iso: string, now: Date = new Date()): string {
  const s = Math.floor((Date.parse(iso) - now.getTime()) / 1000);
  if (!Number.isFinite(s)) return "";
  if (s <= 0) return "expired";
  const m = Math.floor(s / 60);
  if (m < 60) return `${Math.max(m, 1)} min`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h} h`;
  const d = Math.floor(h / 24);
  return `${d} d ${h % 24} h`;
}

// ttlLabel is an extension's length as the button says it: "72 h", "30 min".
export function ttlLabel(seconds: number): string {
  if (seconds < 3600) return `${Math.max(Math.round(seconds / 60), 1)} min`;
  const h = Math.round(seconds / 3600);
  return h % 24 === 0 && h >= 48 ? `${h / 24} days` : `${h} h`;
}

// entryHref is where a preview opens: its first entry point with an address.
export const entryHref = (p: Pick<Preview, "entries">): string | undefined => p.entries.find((e) => e.url)?.url;

// previewForChangeRequest is the live-or-latest preview an issue's change request belongs to.
export const previewForChangeRequest = (previews: Preview[], repo: string, number: number): Preview | undefined =>
  previews.find((p) => p.change_requests.some((c) => c.repo === repo && c.number === number));

export function removeConfirmation(p: Pick<Preview, "key" | "status">): Confirmation {
  return {
    title: `Remove preview ${p.key}?`,
    lines: [
      p.status === "queued" ? "It never started: it leaves the queue." : "Its environment is taken down and its address stops working.",
      "A new push to its change request makes a new preview.",
    ],
    blocked: false,
    typeToConfirm: null,
    confirmLabel: "Remove preview",
  };
}

async function post(fetchFn: Fetch, project: string, key: string, action: "extend" | "remove"): Promise<Preview> {
  const r = await fetchFn(`/api/projects/${encodeURIComponent(project)}/previews/${encodeURIComponent(key)}/${action}`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as Preview;
}

export const extendPreview = (fetchFn: Fetch, project: string, key: string) => post(fetchFn, project, key, "extend");
export const removePreview = (fetchFn: Fetch, project: string, key: string) => post(fetchFn, project, key, "remove");
