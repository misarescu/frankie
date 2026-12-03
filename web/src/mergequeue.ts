// The merge queue view (D156): what GET /api/projects/{project}/merge-queue
// returns, and how the queue page words what each entry is doing.

export type QueueCheck = { name: string; state: string; url?: string };

export type QueueState = "waiting" | "starting" | "updating" | "gates" | "ci" | "merging" | "held" | "green" | "syncing" | "resetting";

export type QueueEntry = {
  position: number;
  issue_key: string;
  issue_title: string;
  issue_status?: string;
  run_id?: string;
  change_request_url?: string;
  change_request_number: number;
  branch?: string;
  head_sha?: string;
  // Entries tested together (M16, D206): the place among them (1-based; absent
  // outside a batch), how many there are, and the commit the entry's gates and
  // CI run on: its change on top of the base branch and the entries before it.
  batch_position?: number;
  batch_size?: number;
  candidate_sha?: string;
  state: QueueState;
  step?: string;
  step_status?: string;
  since?: string;
  tries?: number;
  checks?: QueueCheck[];
  // The repository whose queue the entry is in.
  repo?: string;
  // A change set (M15, D179): change requests of one run in several repositories,
  // which merge together in the project's order. set_repos are the repositories of
  // its members in the queues; waiting_for, on a held entry, those not green yet.
  set_id?: string;
  set_repos?: string[];
  waiting_for?: string[];
  // The change request that takes a merged member back out.
  revert?: boolean;
};

export type RepoQueue = {
  repo: string;
  base_branch?: string;
  primary: boolean;
  entries: QueueEntry[];
  // Set while the queue waits for more change requests to fill a batch.
  filling_until?: string;
};

export type MergeQueue = {
  repo?: string;
  base_branch?: string;
  // "workflow" is the queue workflow's own answer; "database" is read from
  // Postgres when the control plane runs without Temporal.
  source: "workflow" | "database";
  entries: QueueEntry[];
  filling_until?: string;
  // Every repository's queue, in the project's declared order; entries are the primary's.
  queues?: RepoQueue[];
};

// queueAction says what the queue is doing with an entry, or waiting on.
export function queueAction(e: Pick<QueueEntry, "state" | "step" | "tries" | "waiting_for">, base = "the base branch"): string {
  switch (e.state) {
    case "held": return `Green, holding the head of the queue${e.waiting_for?.length ? ` until ${e.waiting_for.map(shortRepo).join(" and ")} ${e.waiting_for.length === 1 ? "is" : "are"} green` : ""}`;
    case "waiting": return "Waiting for the entries ahead";
    case "starting": return "Checking the change request";
    case "updating": return `Updating the branch with ${base}${(e.tries ?? 0) > 1 ? ` (try ${e.tries})` : ""}`;
    case "gates": return `Re-running the ${e.step ?? "command"} gate on the updated commit`;
    case "ci": return "Waiting for the repo's CI";
    case "merging": return "Merging";
    case "green": return "Green, waiting for the entries before it to merge";
    case "syncing": return `Syncing the branch with ${base} after the entries before it`;
    case "resetting": return "Putting the branch back after its commit turned red";
  }
}

// splitBatch separates the entries tested together from those behind them.
export function splitBatch(entries: QueueEntry[]): { batch: QueueEntry[]; rest: QueueEntry[] } {
  const batch = entries.filter((e) => (e.batch_position ?? 0) > 0);
  return batch.length > 1 ? { batch, rest: entries.filter((e) => !(e.batch_position ?? 0)) } : { batch: [], rest: entries };
}

// batchTitle heads a group of entries tested together.
export const batchTitle = (n: number): string => `Batch of ${n}, tested together`;

// fillingNote says the queue waits for more change requests to fill a batch.
export const fillingNote = (time: string): string => `Waiting for more change requests to fill a batch, until ${time}`;

// shortRepo is a repository's name without its owner.
export const shortRepo = (repo: string): string => repo.slice(repo.lastIndexOf("/") + 1);

// setNote says what a change set's member merges with, or what a revert is.
export function setNote(e: Pick<QueueEntry, "set_id" | "set_repos" | "repo" | "revert">): string | undefined {
  if (e.revert) return "Takes a merged change request back out";
  const others = (e.set_repos ?? []).filter((r) => r !== e.repo);
  if (!e.set_id || others.length === 0) return undefined;
  return `Merges with ${others.map(shortRepo).join(" and ")}, in the project's order`;
}

// queueSince says what the time beside an action means.
export const queueSince = (e: Pick<QueueEntry, "state">): string => (e.state === "waiting" ? "in the queue since" : "since");

// checkTone is the tone a check's chip takes.
export function checkTone(state: string): "ok" | "bad" | "warn" | "neutral" {
  switch (state) {
    case "success": return "ok";
    case "failure": return "bad";
    case "pending": return "warn";
    default: return "neutral";
  }
}

// checksSummary is "2 of 3 checks passed" for the checks an entry waits on.
export function checksSummary(checks: QueueCheck[]): string {
  const passed = checks.filter((c) => c.state === "success").length;
  return `${passed} of ${checks.length} check${checks.length === 1 ? "" : "s"} passed`;
}
