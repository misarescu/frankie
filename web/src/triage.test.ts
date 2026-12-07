import { expect, test } from "bun:test";
import { decideTriage, triageSummary, triageWaits, type TriageDecision } from "./triage";

const d = (o: Partial<TriageDecision>): TriageDecision => ({ state: "picked", candidates: [], ...o });

// M21 (D270): the issue page says which workflow runs and why.
test("a decision is summarised for the issue's details", () => {
  expect(triageSummary(undefined)).toBeUndefined();
  expect(triageSummary(d({ workflow: "refactor", picked: "refactor", reason: "it restructures" }))).toBe("refactor, picked by triage: it restructures");
  expect(triageSummary(d({ state: "awaiting", picked: "refactor" }))).toBe("triage picked refactor; waits for a person");
  expect(triageSummary(d({ state: "overridden", workflow: "feature", picked: "refactor", decided_by: "ana" }))).toBe("feature, chosen by ana instead of refactor");
  expect(triageSummary(d({ state: "failed", workflow: "bug-fix", error: "no pick" }))).toBe("bug-fix, the default: triage failed (no pick)");
  expect(triageSummary(d({ state: "canceled", picked: "refactor" }))).toBe("not decided: the issue was canceled while triage's pick of refactor waited for a person");
  expect(triageWaits(d({ state: "awaiting" }))).toBe(true);
  expect(triageWaits(d({ state: "canceled" }))).toBe(false);
  expect(triageWaits(d({}))).toBe(false);
});

test("a decision posts the workflow and reads the API's error", async () => {
  let sent: { url: string; body: string } | undefined;
  const ok = async (url: string, init?: RequestInit) => {
    sent = { url, body: String(init?.body) };
    return new Response(JSON.stringify(d({ state: "confirmed", workflow: "refactor" })), { status: 200 });
  };
  expect((await decideTriage(ok, "gc-4", "refactor")).state).toBe("confirmed");
  expect(sent).toEqual({ url: "/api/issues/gc-4/triage", body: '{"workflow":"refactor"}' });
  await expect(decideTriage(async () => new Response("conflict\n", { status: 409 }), "gc-4", "refactor")).rejects.toThrow("conflict");
  await expect(decideTriage(ok, "gc-4", " ")).rejects.toThrow("choose a workflow");
});
