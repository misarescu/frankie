// The merge queue view (D156): what GET /api/projects/{project}/merge-queue
// returns, and how the queue page words what each entry is doing.

export type QueueCheck = { name: string; state: string; url?: string };

export type QueueState = "waiting" | "starting" | "updating" | "gates" | "ci" | "merging";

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
  state: QueueState;
  step?: string;
  step_status?: string;
  since?: string;
  tries?: number;
  checks?: QueueCheck[];
};

export type MergeQueue = {
  repo?: string;
  base_branch?: string;
  // "workflow" is the queue workflow's own answer; "database" is read from
  // Postgres when the control plane runs without Temporal.
  source: "workflow" | "database";
  entries: QueueEntry[];
};

// queueAction says what the queue is doing with an entry, or waiting on.
export function queueAction(e: Pick<QueueEntry, "state" | "step" | "tries">, base = "the base branch"): string {
  switch (e.state) {
    case "waiting": return "Waiting for the entries ahead";
    case "starting": return "Checking the change request";
    case "updating": return `Updating the branch with ${base}${(e.tries ?? 0) > 1 ? ` (try ${e.tries})` : ""}`;
    case "gates": return `Re-running the ${e.step ?? "command"} gate on the updated commit`;
    case "ci": return "Waiting for the repo's CI";
    case "merging": return "Merging";
  }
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
