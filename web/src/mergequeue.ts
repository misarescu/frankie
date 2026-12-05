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
  // The change requests the queue merged last, newest first (D228).
  merged?: MergedChange[];
};

// MergedChange is a change request an issue's run merged (D228): reverted once
// a revert took it back out, reverting while one is under way. revert_refusal
// says why it cannot be reverted from Frankie; absent when it can.
export type MergedChange = {
  issue_key: string;
  issue_title: string;
  issue_status: string;
  repo: string;
  number: number;
  url: string;
  merge_sha?: string;
  merged_at?: string;
  status: "merged" | "reverted";
  reverting: boolean;
  revert_refusal?: string;
};

// mergedState is what the merged list says of a change request.
export function mergedState(m: Pick<MergedChange, "status" | "reverting">): { label: string; tone: "ok" | "warn" | "neutral" } {
  if (m.status === "reverted") return { label: "reverted", tone: "neutral" };
  if (m.reverting) return { label: "reverting", tone: "warn" };
  return { label: "merged", tone: "ok" };
}

// revertNote is what the revert dialog says Frankie does (D228).
export const revertNote = (m: Pick<MergedChange, "number" | "issue_title">, base = "the base branch"): string =>
  `Frankie opens a change request that reverts #${m.number} (${m.issue_title}) on ${base}. It goes through the merge queue like any other change.`;

// DoingStep is a step of what the queue does now: done, running, waiting or failed.
export type DoingStep = { label: string; detail: string; state: "ok" | "run" | "idle" | "bad" };

// Doing is what the queue does now, for the panel above it: its steps, and how
// far it got (0 to 100).
export type Doing = { title: string; steps: DoingStep[]; value: number; sha?: string };

// QueueBadge is the chip a queue row wears (D225): what the entry is doing, in
// a few words and a tone; wait marks one that needs a person.
export type QueueBadge = { label: string; tone: "ok" | "primary" | "warn" | "neutral" | "bad"; wait?: boolean };

// queueBadge is an entry's state as a chip: green in batch, gates running,
// waiting in batch and so on.
export function queueBadge(e: Pick<QueueEntry, "state" | "batch_position">): QueueBadge {
  const inBatch = (e.batch_position ?? 0) > 0;
  switch (e.state) {
    case "green": return { label: inBatch ? "green in batch" : "green", tone: "ok" };
    case "held": return { label: "green, holding", tone: "warn", wait: true };
    case "waiting": return { label: inBatch ? "waiting in batch" : "waiting", tone: "neutral" };
    case "starting": return { label: "checking", tone: "primary" };
    case "updating": return { label: "updating branch", tone: "primary" };
    case "gates": return { label: "gates running", tone: "primary" };
    case "ci": return { label: "CI running", tone: "primary" };
    case "merging": return { label: "merging", tone: "primary" };
    case "syncing": return { label: "syncing branch", tone: "primary" };
    case "resetting": return { label: "resetting branch", tone: "warn" };
  }
}

const stages = ["Update the branch", "Re-run the gates", "Wait for the repo's CI", "Merge"] as const;
const stageOf: Partial<Record<QueueState, number>> = { starting: 0, updating: 0, syncing: 0, resetting: 0, gates: 1, ci: 2, merging: 3, held: 3, green: 3 };

// doingNow is what the queue is doing now (D225): the batch it tests, each
// entry a step, or the stages of the entry it works on; null while it waits.
export function doingNow(entries: QueueEntry[]): Doing | null {
  const { batch } = splitBatch(entries);
  if (batch.length > 1) {
    const steps = batch.map((e): DoingStep => ({
      label: `${e.issue_key} · ${e.issue_title}`,
      detail: `candidate ${e.batch_position} · ${e.state === "green" ? "green" : e.state === "waiting" ? "waiting" : queueAction(e).toLowerCase()}`,
      state: e.state === "green" ? "ok" : e.state === "waiting" ? "idle" : "run",
    }));
    const green = steps.filter((s) => s.state === "ok").length;
    return { title: "testing a batch", sha: batch.at(-1)?.candidate_sha ?? batch[0]?.candidate_sha, steps, value: Math.round(((green + 0.5 * steps.filter((s) => s.state === "run").length) / steps.length) * 100) };
  }
  const e = entries[0];
  if (!e || e.state === "waiting") return null;
  const at = stageOf[e.state] ?? 0;
  const held = e.state === "held";
  const steps = stages.map((label, i): DoingStep => ({
    label,
    detail: i === at ? queueAction(e) : i < at ? "done" : "",
    state: i < at ? "ok" : i === at ? (held ? "idle" : "run") : "idle",
  }));
  return { title: `${e.issue_key} · ${e.issue_title}`, sha: e.candidate_sha ?? e.head_sha, steps, value: Math.round(((at + (held ? 1 : 0.5)) / stages.length) * 100) };
}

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

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// RevertReply names the change request a revert takes out (D228).
export type RevertReply = { key: string; number: number; provider_ref: string; repo: string };

// revertIssue asks Frankie to revert a merged issue's change request, with why
// (D228); a refusal throws with the control plane's reason.
export async function revertIssue(fetchFn: Fetch, key: string, reason: string): Promise<RevertReply> {
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/revert`, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ reason }),
  });
  if (r.status !== 202) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as RevertReply;
}
