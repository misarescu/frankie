import { expect, test } from "bun:test";
import { isConnectionError, label, parseStreamEvent, summary, type RunEvent } from "./events";

const ev = (type: string, payload: Record<string, unknown>): RunEvent => ({ seq: 1, time: "", type, payload });

test("summarizes each event type", () => {
  expect(summary(ev("assistant_message", { text: "hi" }))).toBe("hi");
  expect(summary(ev("tool_call", { name: "Bash", input: { command: "ls" } }))).toBe("ls");
  expect(summary(ev("tool_call", { name: "Read", input: { file_path: "a.go" } }))).toBe("a.go");
  expect(summary(ev("tool_call", { name: "Task", input: { prompt: "x" } }))).toBe('{"prompt":"x"}');
  expect(summary(ev("token_usage", { cost_usd: 0.0832117, turns: 7, output_tokens: 1678 }))).toBe("$0.0832 · 7 turns · 1678 output tokens");
  expect(summary(ev("state_change", { entity: "run", from: "running", to: "succeeded" }))).toBe("Run: running → succeeded");
  expect(summary(ev("state_change", { entity: "step_run", from: "pending", to: "running" }))).toBe("Step: pending → running");
  expect(summary(ev("done", { status: "succeeded", commit_sha: "abc" }))).toBe("succeeded · abc");
  expect(summary(ev("error", { message: "run failed", detail: "no changes" }))).toBe("run failed: no changes");
  expect(summary(ev("file_diff", { path: "a.go", diff: "+x" }))).toBe("a.go\n+x");
  expect(summary(ev("intervention", { action: "steer", by: "ana", text: "use the helper", delivered: true }))).toBe("ana steered: use the helper");
  expect(summary(ev("question", { question_id: "q1", question: "Which port?" }))).toBe("asked: Which port?");
  expect(summary(ev("open_issue", { request_id: "r1", type: "bug", title: "Retry flake", body: "b" }))).toBe("asked to open a bug: Retry flake");
  expect(summary(ev("issue_opened", { request_id: "r1", key: "gc-12", url: "u", title: "Retry flake" }))).toBe("opened gc-12: Retry flake");
  expect(summary(ev("issue_opened", { request_id: "r1", title: "Retry flake", error: "this step opened 5 issues already" })))
    .toBe("not opened (Retry flake): this step opened 5 issues already");
  expect(label(ev("issue_opened", { key: "gc-12" }))).toBe("Follow-up issue");
  expect(label(ev("issue_opened", { error: "x" }))).toBe("Follow-up issue refused");
  expect(summary(ev("factory_call", { request_id: "r1", tool: "release_status", arguments: {} }))).toBe("release_status");
  expect(summary(ev("factory_call", { request_id: "r2", tool: "stage_status", arguments: { stage: "staging" } }))).toBe('stage_status {"stage":"staging"}');
  expect(label(ev("factory_call", { tool: "propose_rollout_step" }))).toBe("Factory: propose_rollout_step");
  expect(summary(ev("intervention", { action: "abort", by: "ana", text: "wrong", delivered: false }))).toBe("ana aborted: wrong (the session had already ended)");
  expect(summary(ev("intervention", { action: "answer", by: "ana", text: "8080", question_id: "q1", delivered: true }))).toBe("ana answered: 8080");
  expect(summary(ev("intervention", { action: "answer", by: "ana", text: "8080", question_id: "q1", delivered: false }))).toBe("ana answered: 8080 (the agent no longer waited for it)");
});

test("tolerates missing fields", () => {
  expect(summary(ev("assistant_message", {}))).toBe("");
  expect(summary(ev("unknown_kind", { a: 1 }))).toBe('{"a":1}');
});

// EventSource fires its own "error" event (no data) when the connection drops,
// under the same name as the transcript's "error" events.
test("parses transcript messages and ignores EventSource's own events", () => {
  const msg = new MessageEvent("error", { data: JSON.stringify(ev("error", { message: "run failed" })) });
  expect(parseStreamEvent(msg)?.payload.message).toBe("run failed");
  expect(parseStreamEvent(new Event("error"))).toBeNull();
  expect(parseStreamEvent(new MessageEvent("tool_call", { data: "not json" }))).toBeNull();
});

test("tells a dropped connection from a transcript error event", () => {
  expect(isConnectionError(new Event("error"))).toBe(true);
  expect(isConnectionError(new MessageEvent("error", { data: "{}" }))).toBe(false);
});

test("M5.1: labels events in plain words", () => {
  expect(label(ev("assistant_message", {}))).toBe("Agent");
  expect(label(ev("tool_call", { name: "Bash" }))).toBe("Tool: Bash");
  expect(label(ev("state_change", {}))).toBe("Status");
  expect(label(ev("command_output", {}))).toBe("Command output");
  expect(label(ev("intervention", { action: "answer" }))).toBe("Answer");
  expect(label(ev("intervention", { action: "steer" }))).toBe("Steer");
  expect(label(ev("new_kind", {}))).toBe("new kind");
});

test("M5.1: summarizes gate results by command and by reviewer", () => {
  expect(summary(ev("gate_result", { type: "command", verdict: "fail",
    details: { commands: [{ command: "mise run lint", exitCode: 0 }, { command: "mise run test", exitCode: 1 }, { command: "x", exitCode: null, reason: "timeout" }] } })))
    .toBe("command gate failed\nmise run lint: exit 0\nmise run test: exit 1\nx: did not run (timeout)");
  expect(summary(ev("gate_result", { type: "agent-verdict", verdict: "pass",
    details: { reviews: [{ role: "code-reviewer", verdict: "pass", summary: "looks right" }, { step: "b", error: "no JSON" }] } })))
    .toBe("agent-verdict gate passed\ncode-reviewer pass: looks right\nb no verdict: no JSON");
  // M6 (D90): the repo's own CI, failed checks first.
  expect(summary(ev("gate_result", { type: "provider-checks", verdict: "fail", details: { sha: "abc", state: "failure",
    checks: [{ name: "lint", state: "success" }, { name: "test", state: "failure", summary: "2 tests failed", url: "https://ci/1" }] } })))
    .toBe("provider-checks gate failed\ntest: failure (2 tests failed) https://ci/1\nlint: success");
  // M7 (D120): a failed check's log follows it.
  expect(summary(ev("gate_result", { type: "provider-checks", verdict: "fail", details: { sha: "abc", state: "failure",
    checks: [{ name: "test", state: "failure", url: "https://ci/1", log: "Run make test\nError: exit 2" }] } })))
    .toBe("provider-checks gate failed\ntest: failure https://ci/1\nRun make test\nError: exit 2");
  expect(summary(ev("gate_result", { type: "provider-checks", verdict: "pass", details: { sha: "abc", state: "none" } })))
    .toBe("provider-checks gate passed\nthe repo has no CI checks on this commit");
  expect(summary(ev("gate_result", { type: "human", verdict: "escalated" }))).toBe("human gate escalated to a person");
});

test("M6: image builds and their logs read as such", () => {
  expect(label(ev("image_build", {}))).toBe("Image build");
  expect(summary(ev("image_build", { image: "toolchain", tag: "tc-1", status: "building" }))).toBe("building the toolchain image tc-1");
  expect(summary(ev("image_build", { image: "dependencies", status: "built", seconds: 61.4 }))).toBe("built the dependency image in 61s");
  expect(summary(ev("image_build", { image: "toolchain", status: "failed", seconds: 39, error: "nodejs.org refused" })))
    .toBe("the toolchain image build failed in 39s: nodejs.org refused");
  expect(summary(ev("image_build", { image: "combined", tag: "cb-1", status: "building" }))).toBe("building the combined toolchain image cb-1");
  expect(summary(ev("build_log", { output: "mise install node@22\n" }))).toBe("mise install node@22\n");
});

test("M6: an investigation's findings read as such", () => {
  expect(label(ev("findings", {}))).toBe("Findings");
  expect(summary(ev("findings", { findings: { root_cause: "stats sum shelf rows", confidence: "high", testable: true } })))
    .toBe("root cause (high confidence): stats sum shelf rows\na test can show it");
  expect(summary(ev("findings", { error: "the final message holds no JSON findings" }))).toBe("no valid findings: the final message holds no JSON findings");
});

test("M7: a preview gate says where it checked the head and what failed", () => {
  expect(summary(ev("gate_result", { type: "preview", verdict: "fail", details: { changeRequest: 152, sha: "ddddddd1234", url: "http://p/pr-152",
    ran: true, summary: "2 of 219 tests failed", failures: [{ test: "gc-9 list tags", message: "expected 200, got 500" }, { test: "gc-9 prefix" }], removed: true } })))
    .toBe("preview gate failed\n#152 at ddddddd on http://p/pr-152\n2 of 219 tests failed\ngc-9 list tags: expected 200, got 500\ngc-9 prefix");
  expect(summary(ev("gate_result", { type: "preview", verdict: "fail", details: { changeRequest: 152, sha: "ddddddd", url: "http://p/pr-152",
    summary: "no room for a preview", inconclusive: true, removeError: "github: 502" } })))
    .toBe("preview gate failed\n#152 at ddddddd on http://p/pr-152\nno room for a preview\nnot removed: github: 502");
});

test("M6: gates for bugs say what they expect and keep", () => {
  expect(summary(ev("gate_result", { type: "command", verdict: "pass", details: { expect_fail: true, commands: [{ command: "mise run test", exitCode: 1 }] } })))
    .toBe("command gate passed\nexpects the commands to fail (a test that shows the bug)\nmise run test: exit 1");
  expect(summary(ev("gate_result", { type: "preserve", verdict: "fail", details: { step: "reproduce", files: ["a_test.go"], changed: [{ file: "a_test.go", status: "modified" }] } })))
    .toBe("preserve gate failed\na_test.go: modified after reproduce wrote it");
  // D97: the lines the step added that the fix lost.
  expect(summary(ev("gate_result", { type: "preserve", verdict: "fail", details: { step: "reproduce", files: ["a_test.go"],
    changed: [{ file: "a_test.go", status: "modified", lines: ["check(t, n, 3)"] }] } })))
    .toBe("preserve gate failed\na_test.go: modified after reproduce wrote it\n  no longer there: check(t, n, 3)");
  expect(summary(ev("gate_result", { type: "preserve", verdict: "pass", details: { step: "reproduce", files: ["a_test.go"] } })))
    .toBe("preserve gate passed\nkeeps what reproduce wrote in 1 files");
});

test("M20 D243: a gate that runs suites lists each suite with its verdict and why", () => {
  expect(summary(ev("gate_result", { type: "command", verdict: "fail", details: {
    suites: [
      { name: "lint", verdict: "passed" },
      { name: "backend", verdict: "failed", reason: "go test ./... exited 1" },
      { name: "e2e", verdict: "not-run", reason: "go test ./... did not run" },
      { name: "web", verdict: "skipped", reason: "no matching paths" },
    ],
    commands: [{ command: "mise run lint", exitCode: 0, suite: "lint" }, { command: "go test ./...", exitCode: 1, suite: "backend" }] } })))
    .toBe("command gate failed\nsuite lint: passed\nsuite backend: failed (go test ./... exited 1)\nsuite e2e: not-run (go test ./... did not run)\nsuite web: skipped (no matching paths)\nlint: mise run lint: exit 0\nbackend: go test ./...: exit 1");
  // Every suite skipped: the gate passes with nothing to run.
  expect(summary(ev("gate_result", { type: "command", verdict: "pass", details: { suites: [{ name: "web", verdict: "skipped", reason: "no matching paths" }] } })))
    .toBe("command gate passed\nsuite web: skipped (no matching paths)");
});

// M21 (D271): an investigation's report, the comment that posts it, and the
// refactoring gate that keeps the existing tests read in plain words.
test("an investigation's report and its comment read as such", () => {
  expect(label(ev("report", {}))).toBe("Report");
  expect(summary(ev("report", { markdown: "**Summary**\n\nIt sorts by rating." }))).toBe("**Summary**\n\nIt sorts by rating.");
  expect(summary(ev("report", { error: "the final message holds no JSON report" }))).toBe("no valid report: the final message holds no JSON report");
  expect(label(ev("issue_comment", {}))).toBe("Comment on the issue");
  expect(summary(ev("issue_comment", { posted: true, ref: "https://github.com/o/r/issues/4" }))).toBe("posted the report on https://github.com/o/r/issues/4");
  expect(summary(ev("issue_comment", { posted: false, note: "the issue has no tracker issue; the report stays on the run" }))).toBe("the issue has no tracker issue; the report stays on the run");
});

test("a tests-unchanged gate names the existing tests a change touched", () => {
  const gate = (verdict: string, changed: { file: string; status: string }[]) => summary(ev("gate_result", { type: "tests-unchanged", verdict, details: { changed } }));
  expect(gate("pass", [])).toBe("tests-unchanged gate passed\nno existing test file changed");
  expect(gate("fail", [{ file: "internal/search/rank_test.go", status: "modified" }])).toBe("tests-unchanged gate failed\ninternal/search/rank_test.go: modified");
});

test("M21 D272: a benchmark gate result shows both sides' samples, the medians, the gain and p", () => {
  expect(summary(ev("gate_result", { type: "benchmark", verdict: "fail", details: {
    suite: "bench", metric: "latency", unit: "ms", better: "lower", minGain: 5, runs: 3, base: [100, 101, 99], head: [97, 98, 96],
    baseMedian: 100, headMedian: 97, gain: 3, p: 0.05, keep: false, reason: "gain 3.00% is below the minimum 5.00%" } })))
    .toBe("benchmark gate failed\nbench, latency (lower is better), 3 runs on each side\nbase: median 100 ms, samples [100, 101, 99] ms\n"
      + "change: median 97 ms, samples [97, 98, 96] ms\ngain 3.00% (at least 5% wanted), one-sided Mann-Whitney p = 0.0500\ngain 3.00% is below the minimum 5.00%");
  // A suite that could not be compared says why and shows the end of its output.
  expect(summary(ev("gate_result", { type: "benchmark", verdict: "fail", details: {
    suite: "bench", better: "lower", runs: 6, error: "the suite bench exited 2 on the head, run 1", logTail: "panic: nil map" } })))
    .toBe("benchmark gate failed\nthe suite bench exited 2 on the head, run 1\nbench (lower is better), 6 runs on each side\npanic: nil map");
});
