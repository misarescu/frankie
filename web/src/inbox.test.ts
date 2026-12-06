import { expect, test } from "bun:test";
import type { Approval } from "./approvals";
import { canDecideGate, emptyInbox, flagGateKey, gateTitle, inboxCounts, inboxItems, isProtected, ofKind, previewGateNumber, releaseGateSHA, releaseOf } from "./inbox";
import type { PlanInbox } from "./plan";
import type { Question } from "./questions";
import type { Spec } from "./specs";
import type { TriageInbox } from "./triage";

const gate = (o: Partial<Approval>): Approval => ({
  step_run_id: "g1", run_id: "r1", step: "approve", issue_key: "vfy-6", project: "vfy", issue_title: "Lint", reason: "Protected paths changed: .golangci.yml",
  expires_at: "2026-11-29T12:00:00Z", created_at: "2026-11-28T10:00:00Z", ...o,
});
const question = (o: Partial<Question>): Question => ({
  id: "q1", step_run_id: "s1", run_id: "r2", step: "implement", issue_key: "vfy-12", project: "vfy", issue_title: "Emails", question: "Which sender?",
  created_at: "2026-11-28T11:00:00Z", ...o,
});
const spec = (o: Partial<Spec>): Spec => ({
  key: "vfy-5", type: "story", title: "Tags", project: "verify/demo", spec: "", acceptance_criteria: [], file_hints: [], original_spec: "", labels: [], ...o,
});

// M9 (roadmap "Approvals"): one inbox, questions first, filtered by kind, with counts per kind.
test("the inbox lists questions, then gates oldest first, then specs, then plans", () => {
  const items = inboxItems(
    [question({ id: "q2", created_at: "2026-11-28T12:00:00Z" }), question({})],
    [gate({ step_run_id: "g2", created_at: "2026-11-28T11:30:00Z" }), gate({})],
    [spec({})],
    [{ key: "vfy-9", state: "proposed", items: [], written: [] } as unknown as PlanInbox],
    [{ key: "vfy-11", triage: { state: "awaiting", candidates: [] } } as unknown as TriageInbox],
  );
  expect(items.map((i) => `${i.kind}:${i.id}`)).toEqual(["question:q1", "question:q2", "gate:g1", "gate:g2", "spec:vfy-5", "plan:vfy-9", "triage:vfy-11"]);
  expect(inboxCounts(items)).toEqual({ all: 7, gate: 2, question: 2, spec: 1, plan: 1, triage: 1 });
  expect(ofKind(items, "triage").map((i) => i.id)).toEqual(["vfy-11"]);
  expect(ofKind(items, "gate").map((i) => i.id)).toEqual(["g1", "g2"]);
  expect(ofKind(items, "plan").map((i) => i.id)).toEqual(["vfy-9"]);
  expect(ofKind(items, undefined)).toHaveLength(7);
  expect(inboxCounts([])).toEqual({ all: 0, gate: 0, question: 0, spec: 0, plan: 0, triage: 0 });
  // Plans are optional, as for a control plane that has none.
  expect(inboxItems([], [], [spec({})])).toHaveLength(1);
});

// D139: a gate before a release stage names its release, not an issue.
test("a release stage's gate is told from an issue's", () => {
  expect(releaseGateSHA({ issue_key: "release-fedcba9" })).toBe("fedcba9");
  expect(releaseGateSHA({ issue_key: "vfy-6" })).toBeUndefined();
  expect(releaseGateSHA({ issue_key: "release-12" })).toBeUndefined();
});

test("a release gate finds its release by its run, else by commit and repository", () => {
  const a = gate({ run_id: "r9", issue_key: "release-fedcba9", issue_title: "Release fedcba9 of verify/demo", step: "production" });
  const releases = [
    { id: "other-repo", sha: "fedcba9876", repo: "verify/other" },
    { id: "rel-1", sha: "fedcba9876", repo: "verify/demo" },
  ];
  expect(releaseOf(a, [{ ID: "r9", ReleaseID: "from-run" }], releases)).toBe("from-run");
  expect(releaseOf(a, [], releases)).toBe("rel-1");
  expect(releaseOf(a, [], [])).toBeUndefined();
  expect(releaseOf(gate({ run_id: "r9" }), [{ ID: "r9", ReleaseID: "x" }], releases)).toBeUndefined();
});

test("a gate's title says what it asks", () => {
  expect(gateTitle(gate({}))).toBe("Protected paths changed in vfy-6");
  expect(isProtected(gate({ reason: "Merge approval required (needs-merge-approval)" }))).toBe(false);
  expect(gateTitle(gate({ reason: "Merge approval required", step: "merge-approval" }))).toBe("The merge-approval gate of vfy-6");
  expect(gateTitle(gate({ issue_key: "release-fedcba9", step: "production" }))).toBe("Deploy fedcba9 to production");
  expect(gateTitle(gate({ issue_key: "release-fedcba9", step: "production" }), "v0.2.0")).toBe("Deploy v0.2.0 to production");
});

// M12 (D151, D158): a preview check's gate names its change request, not an issue or a release.
test("a preview check's gate is told apart from an issue's and a release's", () => {
  const check = gate({ issue_key: "preview-7", issue_title: "o/r#7 Add shelves", step: "approve" });
  expect(previewGateNumber(check)).toBe(7);
  expect(releaseGateSHA(check)).toBeUndefined();
  expect(previewGateNumber(gate({}))).toBeUndefined();
  expect(previewGateNumber(gate({ issue_key: "release-fedcba9" }))).toBeUndefined();
  expect(previewGateNumber(gate({ issue_key: "preview-x" }))).toBeUndefined();
  expect(gateTitle(check)).toBe("Check o/r#7 Add shelves in a preview");
  expect(releaseOf(check, [], [{ id: "rel-1", sha: "fedcba9876", repo: "o/r" }])).toBeUndefined();
});

// M13 (D161): a flag rollout step's gate names its flag, not an issue, a release or a change request.
test("a flag rollout step's gate is told apart from the others", () => {
  const g = gate({ issue_key: "flag-new-ui", issue_title: "Flag new-ui of o/r", step: "percentage-25", flag_project: "gc" });
  expect(flagGateKey(g)).toBe("new-ui");
  expect(flagGateKey(gate({}))).toBeUndefined();
  expect(flagGateKey(gate({ issue_key: "flag-12" }))).toBeUndefined();
  expect(flagGateKey(gate({ issue_key: "release-fedcba9" }))).toBeUndefined();
  expect(flagGateKey(gate({ issue_key: "preview-7" }))).toBeUndefined();
  expect(releaseGateSHA(g)).toBeUndefined();
  expect(previewGateNumber(g)).toBeUndefined();
  expect(gateTitle(g)).toBe("Roll new-ui out to 25% of users");
  expect(gateTitle(gate({ issue_key: "flag-new-ui", step: "internal" }))).toBe("Roll new-ui out to internal users");
  expect(gateTitle(gate({ issue_key: "flag-new-ui", step: "test-pool" }))).toBe("Roll new-ui out to the test pool");
  expect(gateTitle(gate({ issue_key: "flag-new-ui", step: "full" }))).toBe("Roll new-ui out to everyone");
  expect(emptyInbox("gate").body).toContain("flag rollout step");
});

test("an empty inbox says what would appear, per kind", () => {
  expect(emptyInbox().title).toBe("Nothing waits for you");
  expect(emptyInbox("question").title).toBe("No agent waits for an answer");
  expect(emptyInbox("gate").body).toContain("release stage");
});

test("D188: an issue's gate needs gates.changes there, a release's or a rollout's gates.releases", () => {
  const dan = { admin: false, projects: { gc: { role: "custom", permissions: ["project.view", "gates.changes"] } } };
  const releaser = { admin: false, projects: { gc: { role: "releaser", permissions: ["project.view", "gates.releases"] } } };
  const issueGate = { issue_key: "gc-12", project: "gc" };
  const release = { issue_key: "release-abc1234", project: "gc" };
  const flag = { issue_key: "flag-new-ui", project: "gc" };
  expect(canDecideGate(dan, issueGate)).toBe(true);
  expect(canDecideGate(dan, { issue_key: "dum-3", project: "dum" })).toBe(false);
  expect(canDecideGate(dan, release)).toBe(false);
  expect(canDecideGate(dan, flag)).toBe(false);
  expect(canDecideGate(releaser, release)).toBe(true);
  expect(canDecideGate(releaser, flag)).toBe(true);
  expect(canDecideGate(releaser, { issue_key: "flag-new-ui", project: "dum" })).toBe(false);
  expect(canDecideGate(releaser, issueGate)).toBe(false);
  expect(canDecideGate({ admin: true, projects: {} }, release)).toBe(true);
  expect(canDecideGate(undefined, issueGate)).toBe(false);
});
