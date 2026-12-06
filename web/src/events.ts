// Run transcript events as the control plane API returns them (internal/api).

import { shortSHA } from "./format";

export type RunEvent = {
  seq: number;
  time: string;
  type: string;
  // The step execution the event belongs to; run-level events have none.
  step_run_id?: string;
  payload: Record<string, unknown>;
};

export type RunSummary = {
  ID: string;
  Status: string;
  IssueKey: string;
  IssueTitle: string;
  // A release run (D129) has no issue; it names its release (D130).
  ReleaseID?: string;
  ReleaseSHA?: string;
  ReleaseVersion?: string;
  // A preview check run (D158) has no issue either; it names the change request it checks.
  PreviewCheckID?: string;
  PreviewCheckRepo?: string;
  PreviewCheckNumber?: number;
  PreviewCheckTitle?: string;
  PreviewCheckURL?: string;
  // The agent run of a Verify run (M20, D217) has no issue either; it names the target it verified.
  VerifyRunID?: string;
  VerifyTarget?: string;
  CreatedAt: string;
  StartedAt?: string | null;
  FinishedAt?: string | null;
  CostUSD: number;
};

export const eventTypes = [
  "assistant_message", "tool_call", "tool_result", "file_diff", "command_output",
  "token_usage", "error", "done", "gate_result", "state_change", "intervention", "question", "image_build", "build_log", "findings",
  "open_issue", "issue_opened", "factory_call",
] as const;

// The transcript has an event type named "error", which is also the name of
// EventSource's own connection-error event (no data). Only a MessageEvent with
// string data is a transcript event; anything else under that name means the
// connection dropped and EventSource is reconnecting.

// parseStreamEvent returns the transcript event an SSE message carries, or
// null for EventSource's own events.
export function parseStreamEvent(m: Event): RunEvent | null {
  if (!(m instanceof MessageEvent) || typeof m.data !== "string") return null;
  try {
    return JSON.parse(m.data) as RunEvent;
  } catch {
    return null;
  }
}

// isConnectionError tells EventSource's connection errors from a transcript
// event of type "error", which also reaches es.onerror.
export const isConnectionError = (e: Event): boolean => !(e instanceof MessageEvent);

const str = (v: unknown): string => (v === undefined || v === null ? "" : typeof v === "string" ? v : JSON.stringify(v));

const entities: Record<string, string> = { issue: "Issue", run: "Run", step_run: "Step", change_request: "Change request" };

// label names an event in plain words (M5.1) instead of its wire type.
export function label(e: RunEvent): string {
  const p = e.payload;
  switch (e.type) {
    case "assistant_message": return "Agent";
    case "tool_call": return p.name ? `Tool: ${str(p.name)}` : "Tool call";
    case "tool_result": return "Tool result";
    case "file_diff": return "File changed";
    case "command_output": return "Command output";
    case "token_usage": return "Model usage";
    case "error": return "Error";
    case "done": return "Session ended";
    case "gate_result": return "Gate result";
    case "state_change": return "Status";
    case "question": return "Question for a person";
    case "image_build": return "Image build";
    case "build_log": return "Build log";
    case "findings": return "Findings";
    case "report": return "Report";
    case "issue_comment": return "Comment on the issue";
    case "open_issue": return "Follow-up issue requested";
    case "issue_opened": return p.error ? "Follow-up issue refused" : "Follow-up issue";
    case "factory_call": return `Factory: ${str(p.tool)}`;
    case "intervention": return p.action === "abort" ? "Abort" : p.action === "answer" ? "Answer" : "Steer";
    default: return e.type.replaceAll("_", " ");
  }
}

// toolInput shows the part of a tool call's input a person reads first: the
// command, the file or the pattern; otherwise the whole input.
function toolInput(input: unknown): string {
  if (input && typeof input === "object") {
    const o = input as Record<string, unknown>;
    for (const k of ["command", "file_path", "path", "pattern", "url", "query"]) {
      if (typeof o[k] === "string" && o[k] !== "") return o[k] as string;
    }
  }
  return str(input);
}

const verdicts: Record<string, string> = { pass: "passed", fail: "failed", escalated: "escalated to a person" };

// gateSummary says how a gate ended and why: each command's exit code, or each
// reviewer's verdict.
function gateSummary(p: Record<string, unknown>): string {
  const head = `${str(p.type)} gate ${verdicts[str(p.verdict)] ?? str(p.verdict)}`;
  const d = (p.details ?? {}) as { error?: string; commands?: { command: string; exitCode?: number | null; reason?: string; suite?: string }[];
    suites?: { name: string; verdict: "passed" | "failed" | "skipped" | "not-run"; reason?: string }[];
    reviews?: { role?: string; step?: string; verdict?: string; summary?: string; error?: string }[];
    checks?: { name: string; state: string; summary?: string; url?: string; log?: string }[]; state?: string;
    expect_fail?: boolean; step?: string; files?: string[]; changed?: { file: string; status: string; lines?: string[] }[];
    changeRequest?: number; sha?: string; url?: string; summary?: string; failures?: { test: string; message?: string }[]; removeError?: string;
    suite?: string; metric?: string; unit?: string; better?: string; minGain?: number; runs?: number; base?: number[]; head?: number[];
    baseMedian?: number; headMedian?: number; gain?: number; p?: number; reason?: string; logTail?: string };
  const lines: string[] = [];
  if (d.error) lines.push(d.error);
  // D95: a gate that expects its commands to fail, and one that keeps what a
  // step wrote: the lines it added (D97), quoting those no longer there.
  if (d.expect_fail) lines.push("expects the commands to fail (a test that shows the bug)");
  if (p.type === "preserve") {
    if ((d.changed ?? []).length === 0) lines.push(`keeps what ${d.step ?? "the step"} wrote in ${(d.files ?? []).length} files`);
    for (const c of d.changed ?? []) {
      lines.push(`${c.file}: ${c.status} after ${d.step ?? "the step"} wrote it`);
      for (const l of c.lines ?? []) lines.push(`  no longer there: ${l}`);
    }
  }
  // M21, D271: the existing test files a refactoring touched.
  if (p.type === "tests-unchanged") {
    if ((d.changed ?? []).length === 0 && !d.error) lines.push("no existing test file changed");
    for (const c of d.changed ?? []) lines.push(`${c.file}: ${c.status}`);
  }
  // M21 (D272): a benchmark gate compares the suite's metric on the base and on the change.
  if (p.type === "benchmark") {
    const unit = d.unit ? ` ${d.unit}` : "";
    const list = (xs?: number[]) => `[${(xs ?? []).join(", ")}]${unit}`;
    lines.push(`${d.suite ?? "the suite"}${d.metric ? `, ${d.metric}` : ""} (${d.better ?? "lower"} is better), ${d.runs ?? 0} runs on each side`);
    if (!d.error) {
      lines.push(`base: median ${d.baseMedian ?? 0}${unit}, samples ${list(d.base)}`);
      lines.push(`change: median ${d.headMedian ?? 0}${unit}, samples ${list(d.head)}`);
      lines.push(`gain ${(d.gain ?? 0).toFixed(2)}% (at least ${d.minGain ?? 0}% wanted), one-sided Mann-Whitney p = ${(d.p ?? 1).toFixed(4)}`);
      if (d.reason) lines.push(d.reason);
    }
    if (d.logTail) lines.push(d.logTail);
  }
  // D126: the change request's head checked in a preview of it.
  if (p.type === "preview") {
    lines.push(`#${d.changeRequest ?? "?"} at ${shortSHA(d.sha ?? "")} on ${d.url ?? "the preview"}`);
    if (d.summary) lines.push(d.summary);
    for (const f of d.failures ?? []) lines.push(`${f.test}${f.message ? `: ${f.message}` : ""}`);
    if (d.removeError) lines.push(`not removed: ${d.removeError}`);
  }
  // M20 (D243): each suite of a gate that runs the project's suites, with why a
  // suite failed, was skipped or did not run; its commands follow.
  for (const s of d.suites ?? []) {
    lines.push(`suite ${s.name}: ${s.verdict}${s.reason ? ` (${s.reason})` : ""}`);
  }
  for (const c of d.commands ?? []) {
    lines.push(`${c.suite ? `${c.suite}: ` : ""}${c.command}: ${c.exitCode === undefined || c.exitCode === null ? "did not run" : `exit ${c.exitCode}`}${c.reason ? ` (${c.reason})` : ""}`);
  }
  for (const r of d.reviews ?? []) {
    const v = r.error ? `no verdict: ${r.error}` : `${r.verdict ?? ""}${r.summary ? `: ${r.summary}` : ""}`;
    lines.push(`${r.role || r.step || "reviewer"} ${v}`);
  }
  // The repo's own CI (D90): failed checks first, each with why and where,
  // and how a failed one's log ends (D120).
  if (p.type === "provider-checks") {
    if (d.state === "none") lines.push("the repo has no CI checks on this commit");
    const order = (c: { state: string }) => (c.state === "failure" ? 0 : c.state === "pending" ? 1 : 2);
    for (const c of [...(d.checks ?? [])].sort((a, b) => order(a) - order(b))) {
      lines.push(`${c.name}: ${c.state}${c.summary ? ` (${c.summary})` : ""}${c.url && c.state === "failure" ? ` ${c.url}` : ""}`);
      if (c.log && c.state === "failure") lines.push(c.log);
    }
  }
  return [head, ...lines].join("\n");
}

// summary renders one event as a line of text for the transcript.
export function summary(e: RunEvent): string {
  const p = e.payload;
  switch (e.type) {
    case "assistant_message": return str(p.text);
    case "tool_call": return toolInput(p.input);
    case "command_output": return str(p.output);
    case "tool_result": return str(p.content);
    case "file_diff": return `${str(p.path)}\n${str(p.diff)}`;
    case "token_usage": return `$${Number(p.cost_usd ?? 0).toFixed(4)} · ${str(p.turns)} turns · ${str(p.output_tokens)} output tokens`;
    case "state_change": return `${entities[str(p.entity)] ?? str(p.entity)}: ${str(p.from)} → ${str(p.to)}`;
    case "gate_result": return gateSummary(p);
    case "done": return [str(p.status), p.reason ? `: ${str(p.reason)}` : "", p.commit_sha ? ` · ${str(p.commit_sha)}` : ""].join("");
    case "error": return p.detail ? `${str(p.message)}: ${str(p.detail)}` : str(p.message);
    case "question": return `asked: ${str(p.question)}`;
    case "image_build": {
      // D93: a step waits for its image; the build's log follows as build_log.
      const image = p.image === "dependencies" ? "dependency" : p.image === "combined" ? "combined toolchain" : "toolchain";
      if (p.status === "building") return `building the ${image} image ${str(p.tag)}`;
      const took = p.seconds ? ` in ${Math.round(Number(p.seconds))}s` : "";
      return p.status === "failed" ? `the ${image} image build failed${took}: ${str(p.error)}` : `built the ${image} image${took}`;
    }
    case "build_log": return str(p.output);
    // D177: the agent asks to open a follow-up issue; the control plane writes it
    // at once, as a draft, and answers with its key or why it wrote none.
    case "open_issue": return `asked to open a ${str(p.type) || "task"}: ${str(p.title)}`;
    case "issue_opened": return p.error ? `not opened (${str(p.title)}): ${str(p.error)}` : `opened ${str(p.key)}: ${str(p.title)}`;
    // M17, D211: the agent calls a tool of the factory-driver server; the control plane answers.
    case "factory_call": return `${str(p.tool)}${p.arguments && Object.keys(p.arguments as object).length ? " " + str(p.arguments) : ""}`;
    case "findings": {
      // D94: what an investigation found, or why its answer was not findings.
      if (p.error) return `no valid findings: ${str(p.error)}`;
      const f = (p.findings ?? {}) as { root_cause?: string; confidence?: string; testable?: boolean };
      return `root cause (${f.confidence ?? "?"} confidence): ${f.root_cause ?? ""}\n${f.testable ? "a test can show it" : "no test can show it"}`;
    }
    // M21, D271: an investigation's report as the comment it becomes, and the
    // run posting it on the tracker issue.
    case "report": return p.error ? `no valid report: ${str(p.error)}` : str(p.markdown);
    case "issue_comment": return p.posted ? `posted the report on ${str(p.ref)}` : str(p.note) || "nothing was posted";
    case "intervention": {
      const verb = p.action === "abort" ? "aborted" : p.action === "answer" ? "answered" : "steered";
      const missed = p.action === "answer" ? " (the agent no longer waited for it)" : " (the session had already ended)";
      return `${str(p.by)} ${verb}: ${str(p.text)}${p.delivered === false ? missed : ""}`;
    }
    default: return str(p);
  }
}
