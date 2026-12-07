// Triage as the control plane API returns it (internal/api/triage.go, D270): a
// read-only agent step picks the workflow an issue runs from the project's
// selectable workflows and says why. With `triage: confirm` the pick waits for
// a person to confirm or override it; otherwise it is the issue's workflow.

export type TriageCandidate = { name: string; description?: string };

export type TriageState = "running" | "awaiting" | "picked" | "confirmed" | "overridden" | "failed" | "canceled";

export type TriageDecision = {
  state: TriageState;
  workflow?: string; // the workflow the issue runs; empty while it awaits a person
  picked?: string; // what triage picked, kept when a person overrides it
  reason?: string;
  candidates: TriageCandidate[];
  run_id?: string;
  error?: string;
  decided_by?: string;
  decided_at?: string;
  created_at?: string;
};

// TriageInbox is a pick waiting for a person in the approvals inbox.
export type TriageInbox = {
  key: string;
  type: string;
  title: string;
  project: string;
  labels: string[];
  source_ref?: string;
  requested_by?: string;
  triage: TriageDecision;
};

// triageWaits: the pick waits for a person.
export const triageWaits = (t: TriageDecision | undefined): boolean => t?.state === "awaiting";

// triageSummary says in a line which workflow the issue runs and why, for the
// issue page's Details; undefined while there is nothing to say.
export function triageSummary(t: TriageDecision | undefined): string | undefined {
  if (!t) return undefined;
  switch (t.state) {
    case "running": return "triage is picking a workflow";
    case "awaiting": return t.picked ? `triage picked ${t.picked}; waits for a person` : "waits for a person";
    case "picked": return `${t.workflow}, picked by triage${t.reason ? `: ${t.reason}` : ""}`;
    case "confirmed": return `${t.workflow}, picked by triage and confirmed by ${t.decided_by || "a person"}${t.reason ? `: ${t.reason}` : ""}`;
    case "overridden": return `${t.workflow}, chosen by ${t.decided_by || "a person"} instead of ${t.picked || "triage's pick"}${t.reason ? `; triage said: ${t.reason}` : ""}`;
    case "failed": return `${t.workflow}, the default: triage failed${t.error ? ` (${t.error})` : ""}`;
    case "canceled": return `not decided: the issue was canceled while triage's pick${t.picked ? ` of ${t.picked}` : ""} waited for a person`;
  }
}

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

// decideTriage confirms the pick (the workflow triage picked) or overrides it
// (any other candidate).
export async function decideTriage(fetchFn: Fetch, key: string, workflow: string): Promise<TriageDecision> {
  if (workflow.trim() === "") throw new Error("choose a workflow");
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/triage`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ workflow }),
  });
  if (r.status !== 200) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as TriageDecision;
}
