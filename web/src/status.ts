// How a status reads (the mockup's chips): its tone and its words. Issues,
// runs, steps, releases, stages and change requests share them.

export type Tone = "neutral" | "outline" | "primary" | "warn" | "ok" | "bad";

const tones: Record<string, Tone> = {
  draft: "neutral", refining: "primary", ready: "outline", running: "primary", queued: "primary", building_image: "primary",
  in_progress: "primary", awaiting_human: "warn", merged: "ok", done: "ok", succeeded: "ok", released: "ok", failed: "bad",
  rolled_back: "bad", canceled: "neutral", pending: "outline", skipped: "outline", "not started": "outline", open: "primary",
  closed: "neutral", inconclusive: "warn", expired: "bad", aborted: "bad", passed: "ok", error: "bad",
  verified: "ok", "not-verifiable": "neutral", "not-verified": "outline",
};

const labels: Record<string, string> = {
  awaiting_human: "waiting for you", rolled_back: "rolled back", in_progress: "in progress", building_image: "building image",
  "not-verifiable": "not verifiable", "not-verified": "not verified",
};

export const statusTone = (s: string): Tone => tones[s] ?? "neutral";

export const statusLabel = (s: string): string => labels[s] ?? s.replaceAll("_", " ");

// isActive: the status moves on by itself.
export const isActive = (s: string): boolean => s === "running" || s === "refining" || s === "in_progress" || s === "building_image" || s === "queued";

// RailState is how a progress rail moves (D223): current flows while work
// goes on, green when all of it finished, red when some failed, still otherwise.
export type RailState = "running" | "done" | "failed" | "idle";

const finishedForRail = new Set(["merged", "released", "done", "succeeded", "skipped", "canceled"]);
const failedForRail = new Set(["failed", "rolled_back", "aborted", "expired"]);

// rail reads a progress rail from the statuses of the parts of a whole (an
// issue's leaves, a run's steps): how far it is and how it moves. Canceled and
// skipped parts count as finished; a whole of only those has not moved.
export function rail(statuses: readonly string[]): { value: number; state: RailState } {
  const finished = statuses.filter((s) => finishedForRail.has(s)).length;
  const value = statuses.length ? (100 * finished) / statuses.length : 0;
  let state: RailState = "idle";
  if (statuses.some((s) => failedForRail.has(s))) state = "failed";
  else if (statuses.some((s) => isActive(s) || s === "awaiting_human")) state = "running";
  else if (statuses.length > 0 && finished === statuses.length && statuses.some((s) => s !== "canceled" && s !== "skipped")) state = "done";
  return { value, state };
}
