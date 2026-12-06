import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  addBranch, addStep, defaultInsertIndex, findStep, outlineOf, problemLine, referencesTo, removeStep, rolesOf, setStepIn, stepAtLine, stepIds, suitesOf, uniqueId,
} from "./workflow-yaml";

// The platform's own definitions are the fixtures: they are what a person starts from.
const dir = join(import.meta.dir, "..", "..", "workflows");
const builtins = readdirSync(dir).filter((f) => f.endsWith(".yaml")).map((f) => [f, readFileSync(join(dir, f), "utf8")] as const);
const defaultBuild = builtins.find(([f]) => f === "feature.yaml")![1];
const bugFix = builtins.find(([f]) => f === "bug-fix.yaml")![1];

function outline(text: string) {
  const r = outlineOf(text);
  if (!r.outline) throw new Error(r.error);
  return r.outline;
}

test("M14 D171: an edit that changes nothing leaves every built-in definition byte for byte as it was", () => {
  expect(builtins.length).toBeGreaterThanOrEqual(5);
  for (const [file, text] of builtins) {
    // Writing the model it already has: the document round trips through the form's own code path.
    const o = outline(text);
    const agent = o.steps.find((s) => s.kind === "agent");
    if (!agent) continue;
    const same = setStepIn(text, agent.at, ["agent", "role"], agent.role);
    expect([file, same]).toEqual([file, text]);
  }
});

test("M14 D171: the outline reads steps, parallel branches, gates and loops from the text", () => {
  const o = outline(defaultBuild);
  expect(o.name).toBe("feature");
  expect(stepIds(o)).toEqual(["implement", "checks", "review", "code-reviewer", "open-change-request", "merge"]);
  const checks = findStep(o, "checks")!;
  expect(checks.kind).toBe("gate");
  expect(checks.gate).toMatchObject({ type: "command", suites: "the run phase", run: [], goto: "implement", maxLoops: 3 });
  const review = findStep(o, "review")!;
  expect(review.kind).toBe("parallel");
  expect(review.gate).toMatchObject({ type: "agent-verdict", require: "all", goto: "implement", maxLoops: 2 });
  // A branch with no id is named after its role.
  expect(review.branches?.map((b) => [b.id, b.role, b.at])).toEqual([["code-reviewer", "code-reviewer", { index: 2, branch: 0 }]]);
  expect(findStep(o, "merge")).toMatchObject({ kind: "action", action: "merge-queue.enqueue", onFail: { goto: "implement", maxLoops: 2 } });
  expect(rolesOf(o)).toEqual(["coder", "code-reviewer"]);
  const bug = outline(bugFix);
  expect(findStep(bug, "decide")?.when).toBe("when investigate.testable is false");
});

test("M14 D171: a definition that does not parse as YAML has no outline, one that is only invalid still draws", () => {
  const broken = outlineOf("name: x\nsteps: [\n");
  expect(broken.outline).toBeUndefined();
  expect(broken.error).toBeTruthy();
  expect(outlineOf("name: x\n").error).toContain("no steps");
  const ghost = outline(defaultBuild.replace("role: coder", "role: ghost"));
  expect(findStep(ghost, "implement")?.role).toBe("ghost");
});

test("M14 D171: setting a step's model changes that line only and keeps every comment", () => {
  const o = outline(defaultBuild);
  const at = findStep(o, "implement")!.at;
  const out = setStepIn(defaultBuild, at, ["agent", "model"], "anthropic/claude-sonnet-5-5");
  expect(out).toBe(defaultBuild.replace("agent: { role: coder }", "agent: { role: coder, model: anthropic/claude-sonnet-5-5 }"));
  // And clearing it returns the text it came from.
  expect(setStepIn(out, at, ["agent", "model"], "")).toBe(defaultBuild);
  // Every comment line is still there.
  for (const line of defaultBuild.split("\n").filter((l) => l.trim().startsWith("#"))) expect(out).toContain(line);
});

test("M14 D171: a harness, a budget and a loop count are written where they belong", () => {
  const at = findStep(outline(defaultBuild), "implement")!.at;
  let t = setStepIn(defaultBuild, at, ["agent", "harness"], "opencode");
  t = setStepIn(t, at, ["budgetUSD"], 2.5);
  const o = outline(t);
  expect(findStep(o, "implement")).toMatchObject({ harness: "opencode", budget: "2.5" });
  expect(t).toContain("budgetUSD: 2.5");
  const checks = findStep(o, "checks")!;
  t = setStepIn(t, checks.at, ["gate", "onFail", "maxLoops"], 5);
  t = setStepIn(t, checks.at, ["gate", "run"], ["mise run lint", "go vet ./..."]);
  expect(findStep(outline(t), "checks")?.gate).toMatchObject({ maxLoops: 5, run: ["mise run lint", "go vet ./..."] });
  expect(t).toContain('run: ["mise run lint", "go vet ./..."]');
  // The comments around the steps survived all of it.
  expect(t).toContain("# A conflict or a failed check after updating");
});

test("M14 D171: a step written on one line keeps its flow style when one of its values changes", () => {
  const text = "name: w\nversion: 1\nsteps:\n  - id: a\n    agent: { role: coder }\n  - id: checks\n    gate: { type: command, run: [\"mise run lint\", \"mise run test\"], onFail: { goto: a, maxLoops: 2 } }\n";
  const checks = findStep(outline(text), "checks")!;
  expect(setStepIn(text, checks.at, ["gate", "onFail", "maxLoops"], 3)).toBe(text.replace("maxLoops: 2", "maxLoops: 3"));
  // Unpadded maps are written as the package pads them, on the line that changed only.
  const tight = text.replace("{ role: coder }", "{role: coder}");
  expect(setStepIn(tight, checks.at, ["gate", "onFail", "maxLoops"], 3)).toBe(tight.replace("maxLoops: 2", "maxLoops: 3"));
});

test("M14 D171: clearing the last field of a map removes the map", () => {
  const text = "name: w\nversion: 1\nsteps:\n  - id: a\n    agent: { role: coder }\n    gate-less: true\n  - id: g\n    gate:\n      type: command\n      onFail: { goto: a }\n";
  const g = findStep(outline(text), "g")!;
  const t = setStepIn(text, g.at, ["gate", "onFail", "goto"], undefined);
  expect(t).not.toContain("onFail");
});

test("M14 D171: adding a step goes before the actions that end a run, with an id no other step has", () => {
  const o = outline(defaultBuild);
  expect(defaultInsertIndex(o)).toBe(3);
  const added = addStep(defaultBuild, { kind: "agent", role: "coder", model: "anthropic/claude-sonnet-5-5" }, defaultInsertIndex(o));
  expect(added.id).toBe("coder");
  const after = outline(added.text);
  expect(after.steps.map((s) => s.id).slice(2, 5)).toEqual(["review", "coder", "open-change-request"]);
  expect(findStep(after, "coder")).toMatchObject({ kind: "agent", role: "coder", model: "anthropic/claude-sonnet-5-5" });
  expect(added.text).toContain("agent: { role: coder, model: anthropic/claude-sonnet-5-5 }");
  // A second one of the same role is numbered.
  expect(addStep(added.text, { kind: "agent", role: "coder" }, 0).id).toBe("coder-2");
  const gate = addStep(defaultBuild, { kind: "command-gate", run: ["make"], goto: "implement" }, 1);
  expect(findStep(outline(gate.text), gate.id)?.gate).toMatchObject({ type: "command", run: ["make"], goto: "implement", maxLoops: 3 });
  expect(findStep(outline(addStep(defaultBuild, { kind: "human-gate" }, 1).text), "approval")?.gate?.type).toBe("human");
  // Comments of the steps around it are kept.
  expect(added.text).toContain("# A conflict or a failed check");
});

test("M14 D171: a branch is added to a group and removed from it", () => {
  const o = outline(defaultBuild);
  const t = addBranch(defaultBuild, findStep(o, "review")!.at.index, "bug-reviewer");
  const review = findStep(outline(t), "review")!;
  expect(review.branches?.map((b) => b.id)).toEqual(["code-reviewer", "bug-reviewer"]);
  const without = removeStep(t, { index: review.at.index, branch: 0 });
  expect(findStep(outline(without), "review")?.branches?.map((b) => b.id)).toEqual(["bug-reviewer"]);
  // A second reviewer of the same role is given a name of its own.
  const twice = addBranch(t, review.at.index, "bug-reviewer");
  expect(findStep(outline(twice), "review")?.branches?.map((b) => b.id)).toEqual(["code-reviewer", "bug-reviewer", "bug-reviewer-2"]);
  // The only branch goes with its group.
  const alone = removeStep(without, { index: review.at.index, branch: 0 });
  expect(findStep(outline(alone), "review")).toBeUndefined();
});

test("M14 D171: removing a step keeps the comments of the others; what points at it is listed", () => {
  const o = outline(defaultBuild);
  expect(referencesTo(o, "implement")).toEqual(["checks", "review", "merge"]);
  expect(referencesTo(o, "open-change-request")).toEqual([]);
  // A `when` and a send-back both name the investigation.
  expect(referencesTo(outline(bugFix), "investigate")).toEqual(["decide", "reproduce", "shows-bug", "keeps-test"]);
  const without = removeStep(defaultBuild, findStep(o, "review")!.at);
  expect(without).not.toContain("type: agent-verdict");
  expect(without).toContain("# A conflict or a failed check after updating");
});

test("M14 D171: text that does not parse is returned as it is", () => {
  const bad = "name: x\nsteps: [\n";
  expect(setStepIn(bad, { index: 0 }, ["agent", "model"], "x")).toBe(bad);
  expect(removeStep(bad, { index: 0 })).toBe(bad);
});

test("M14 D171: a problem is placed on the line its field path or its quoted value names", () => {
  const lines = defaultBuild.split("\n");
  const at = (msg: string, text = defaultBuild) => text.split("\n")[problemLine(text, msg) - 1]!.trim();
  expect(at("steps[1].gate.onFail: goto \"nowhere\" is not an earlier step")).toBe("onFail: { goto: implement, maxLoops: 3 }");
  expect(at("steps[2].parallel[0].agent: no role")).toBe("- agent: { role: code-reviewer }");
  expect(at("steps[0].id: is required")).toBe("- id: implement");
  const withModel = defaultBuild.replace("role: coder", "role: coder, model: gemini/gemini-3.8-flsh");
  expect(at("model gemini/gemini-3.8-flsh is not served by any provider", withModel)).toContain("gemini/gemini-3.8-flsh");
  const ghost = defaultBuild.replace("role: coder", "role: ghost");
  expect(at('step "implement": no built-in role named "ghost"', ghost)).toContain("role: ghost");
  // Nothing in the message points anywhere: the first line.
  expect(problemLine(defaultBuild, "the change has no files")).toBe(1);
  expect(lines.length).toBeGreaterThan(10);
});

test("M14 D171: the cursor's line says which step the preview follows", () => {
  const o = outline(defaultBuild);
  const checks = findStep(o, "checks")!;
  expect(stepAtLine(o, checks.line + 1)?.id).toBe("checks");
  expect(stepAtLine(o, 1)).toBeUndefined();
});

test("M14 D171: ids are made from a word and kept unique", () => {
  expect(uniqueId("Code Reviewer!", [])).toBe("code-reviewer");
  expect(uniqueId("coder", ["coder", "coder-2"])).toBe("coder-3");
  expect(uniqueId("9lives", [])).toBe("step-9lives");
  expect(uniqueId("", [])).toBe("step");
});

test("M20 D243: a gate that selects suites says which, and has no commands to edit", () => {
  const o = outline(defaultBuild);
  const checks = o.steps.find((s) => s.id === "checks")!.gate!;
  expect(checks.suites).toBe("the run phase");
  expect(checks.run).toEqual([]);
  expect(suitesOf({ tags: ["test", "backend"] })).toBe("tagged test, backend");
  expect(suitesOf({ names: ["a:unit"] })).toBe("named a:unit");
  expect(suitesOf(undefined)).toBeUndefined();
  // M20 D244: the bug-fix workflow's gate that must fail selects the suites tagged test.
  expect(outline(bugFix).steps.find((s) => s.gate?.type === "command")!.gate!.suites).toBe("tagged test");
});

test("M21 D269: the outline keeps selectable and description, and an edit leaves them as written", () => {
  const o = outline(defaultBuild);
  expect(o.selectable).toBe(true);
  expect(o.description).toContain("Build a change");
  const plain = outline("name: w\nversion: 1\nsteps:\n  - id: a\n    agent: { role: coder }\n");
  expect(plain.selectable).toBeUndefined();
  expect(plain.description).toBeUndefined();
  const at = findStep(o, "implement")!.at;
  const edited = setStepIn(defaultBuild, at, ["agent", "model"], "anthropic/claude-sonnet-5-5");
  expect(outline(edited).selectable).toBe(true);
  expect(outline(edited).description).toBe(o.description);
  expect(edited).toContain('description: "Build a change to the product: code, tests, review, merge."');
});

test("M21 D272: a benchmark gate says what it measures and keeps", () => {
  const o = outline("name: w\nversion: 1\nsteps:\n  - id: implement\n    agent: { role: coder }\n  - id: bench\n    gate: { type: benchmark, suite: bench, runs: 8, better: higher, minGain: 2%, metric: rps }\n  - id: plain\n    gate: { type: benchmark, suite: bench }\n");
  expect(o.steps[1]?.gate?.benchmark).toBe("suite bench, rps, 8 runs on each side, keeps a change at least 2% better (higher is better) and past noise");
  expect(o.steps[2]?.gate?.benchmark).toBe("suite bench, 6 runs on each side, keeps a change at least 0% better (lower is better) and past noise");
  expect(o.steps[0]?.gate).toBeUndefined();
});

test("M21 D272: the perf workflow has a benchmark gate after its checks", () => {
  const perf = builtins.find(([f]) => f === "perf.yaml")![1];
  const o = outline(perf);
  expect(o.steps.map((s) => s.id)).toEqual(["implement", "checks", "benchmark", "review", "open-change-request", "merge"]);
  expect(o.steps[2]?.gate).toMatchObject({ type: "benchmark", goto: "implement", maxLoops: 2 });
  expect(o.selectable).toBe(true);
});
