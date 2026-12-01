import { expect, test } from "bun:test";
import {
  changedFiles, currentFiles, editPrompt, editRole, graphOf, modelsFor, otherProblems, problemsAt, promptRepoPath, roleSetting, saveChange, SaveRefused,
  setRoleSetting, validateChange, type Harness, type RoleItem, type Validation, type WorkflowsView,
} from "./workflows";

const harnesses: Harness[] = [
  { name: "claude-code", available: true, apis: ["anthropic"], default: true },
  { name: "opencode", available: true, apis: ["anthropic", "openai"] },
];
// The shape of GET /api/models (internal/api/providers.go).
const models = [
  { ref: "openrouter/openai/gpt-5.6-luna", model: "openai/gpt-5.6-luna", provider: "openrouter", kind: "openrouter", api: "openai" },
  { ref: "anthropic/claude-sonnet-5-5", model: "claude-sonnet-5-5", provider: "anthropic", kind: "anthropic", api: "anthropic" },
  { ref: "anthropic/claude-opus-5-5", model: "claude-opus-5-5", provider: "anthropic", kind: "anthropic", api: "anthropic" },
  { ref: "gemini/gemini-4-neon", model: "gemini-4-neon", provider: "google", kind: "gemini", api: "gemini" },
];

test("M14 D169: a harness is offered the models of the APIs it speaks, by provider", () => {
  const cc = modelsFor(models, harnesses[0]);
  expect(cc.map((g) => g.provider)).toEqual(["anthropic"]);
  expect(cc[0]?.models.map((m) => m.ref)).toEqual(["anthropic/claude-opus-5-5", "anthropic/claude-sonnet-5-5"]);
  const oc = modelsFor(models, harnesses[1]);
  expect(oc.map((g) => g.provider)).toEqual(["anthropic", "openrouter"]);
  expect(oc[1]?.models.map((m) => m.model)).toEqual(["openai/gpt-5.6-luna"]);
  // A harness that speaks only Gemini is offered only Gemini's models, grouped by the provider's name.
  const ag = modelsFor(models, { name: "antigravity", available: true, apis: ["gemini"] });
  expect(ag.map((g) => g.provider)).toEqual(["google"]);
  expect(modelsFor(models, undefined).flatMap((g) => g.models)).toHaveLength(4);
  expect(modelsFor([], harnesses[0])).toEqual([]);
});

// D170: a variant is one entry with its effort in the label, and a model from
// before variants has none.
test("M14 D170: the picker lists each variant with its label", () => {
  const variants = [
    { ref: "anthropic/claude-opus-5-5-medium", model: "claude-opus-5-5-medium", label: "Claude Opus 5.5 - Medium", provider: "anthropic", kind: "anthropic", api: "anthropic" },
    { ref: "anthropic/claude-opus-5-5-high-1m", model: "claude-opus-5-5-high-1m", label: "Claude Opus 5.5 - High, 1M", provider: "anthropic", kind: "anthropic", api: "anthropic" },
    { ref: "anthropic/claude-haiku-4-5", model: "claude-haiku-4-5", provider: "anthropic", kind: "anthropic", api: "anthropic" },
  ];
  const [group] = modelsFor(variants, harnesses[0]);
  expect(group?.models.map((m) => m.label || m.model)).toEqual(["claude-haiku-4-5", "Claude Opus 5.5 - High, 1M", "Claude Opus 5.5 - Medium"]);
});

const role = `# The coder.
name: coder
version: 3
system_prompt_file: prompts/coder.md
default_model: anthropic/claude-opus-5-5
output_contract:
  schema: review-verdict
`;

test("M14 D169: a role's fields are read from and written to its YAML, nothing else touched", () => {
  expect(roleSetting(role, "default_model")).toBe("anthropic/claude-opus-5-5");
  expect(roleSetting(role, "default_harness")).toBe("");
  expect(roleSetting('default_harness: "opencode"  # runs it\n', "default_harness")).toBe("opencode");

  // in place
  expect(setRoleSetting(role, "default_model", "anthropic/claude-sonnet-5-5")).toBe(role.replace("claude-opus-5-5", "claude-sonnet-5-5"));
  // new, before the output contract
  const withHarness = setRoleSetting(role, "default_harness", "opencode");
  expect(withHarness).toContain("default_model: anthropic/claude-opus-5-5\ndefault_harness: opencode\noutput_contract:");
  // new, at the end of a role with no contract
  expect(setRoleSetting("name: x\nversion: 1\n", "default_budget_usd", "7.5")).toBe("name: x\nversion: 1\ndefault_budget_usd: 7.5\n");
  expect(setRoleSetting("name: x", "default_budget_usd", "7.5")).toBe("name: x\ndefault_budget_usd: 7.5\n");
  // empty removes the line; a missing one stays missing
  expect(setRoleSetting(role, "default_model", "")).toBe(role.replace("default_model: anthropic/claude-opus-5-5\n", ""));
  expect(setRoleSetting(role, "default_budget_usd", " ")).toBe(role);
  // a nested key of the same name is not a top-level setting
  expect(roleSetting("output_contract:\n  default_model: x\n", "default_model")).toBe("");
});

const workflow = {
  name: "default-build",
  version: 2,
  steps: [
    { id: "implement", agent: { role: "coder", harness: "claude-code" }, budgetUSD: 4 },
    { id: "checks", gate: { type: "command", policy: "blocking", run: ["mise run lint", "mise run test"], onFail: { action: "goto", goto: "implement", maxLoops: 3 } } },
    {
      id: "review",
      parallel: [{ id: "code-reviewer", agent: { role: "code-reviewer", harness: "pi", model: "openrouter/openai/gpt-5.6-terra" } }],
      gate: { type: "agent-verdict", policy: "blocking", require: "all", onFail: { action: "goto", goto: "implement", maxLoops: 2 } },
    },
    { id: "check-bug", agent: { role: "coder" }, when: { step: "investigate", field: "testable", equals: true } },
    { id: "open-change-request", action: "change-request.open" },
    { id: "merge", action: "merge-queue.enqueue", onFail: { action: "goto", goto: "implement", maxLoops: 2 } },
    { id: "approve", gate: { type: "human", policy: "advisory" } },
  ],
};

test("M14 D169: a definition becomes the nodes the page draws, with where a failure goes back to", () => {
  const nodes = graphOf(workflow);
  expect(nodes.map((n) => [n.id, n.kind])).toEqual([
    ["implement", "agent"], ["checks", "gate"], ["review", "parallel"], ["check-bug", "agent"], ["open-change-request", "action"], ["merge", "action"], ["approve", "gate"],
  ]);
  expect(nodes[0]).toMatchObject({ title: "coder", detail: ["claude-code", "budget $4"] });
  expect(nodes[1]).toMatchObject({ title: "command gate", detail: ["mise run lint · mise run test"], loop: { to: "implement", max: 3 } });
  const group = nodes[2]!;
  expect(group.branches?.[0]).toMatchObject({ title: "code-reviewer", detail: ["pi · openrouter/openai/gpt-5.6-terra"] });
  expect(group.gate).toMatchObject({ title: "agent-verdict gate", detail: ["require all"], loop: { to: "implement", max: 2 } });
  expect(nodes[3]?.when).toBe("when investigate.testable is true");
  expect(nodes[5]).toMatchObject({ title: "merge-queue.enqueue", loop: { to: "implement", max: 2 } });
  expect(nodes[6]?.detail).toEqual(["advisory"]);
  expect(nodes[6]?.loop).toBeUndefined();
  expect(graphOf({ name: "x", version: 1, steps: [{ action: "change-request.open" }] })[0]?.id).toBe("step-1");
});

const builtinCoder: RoleItem = {
  name: "coder", path: ".factory/roles/coder.yaml", source: "built-in", builtin: true, yaml: role, prompt_path: "prompts/coder.md", prompt: "Write Go.\n", used_by: [],
};
const repoReviewer: RoleItem = { ...builtinCoder, name: "code-reviewer", path: ".factory/roles/code-reviewer.yaml", source: "repo", prompt_path: "prompts/cr.md", prompt: "Review.\n" };

test("M14 D169: editing a built-in role also writes the prompt beside the copy", () => {
  expect(promptRepoPath("prompts/coder.md")).toBe(".factory/roles/prompts/coder.md");
  const edited = editRole({}, builtinCoder, "name: coder\n");
  expect(edited).toEqual({ ".factory/roles/coder.yaml": "name: coder\n", ".factory/roles/prompts/coder.md": "Write Go.\n" });
  // A prompt already in the draft is not overwritten by a later edit of the role.
  expect(editRole({ ".factory/roles/prompts/coder.md": "Mine.\n" }, builtinCoder, "x")[".factory/roles/prompts/coder.md"]).toBe("Mine.\n");
  // The repo's own role has its prompt already.
  expect(editRole({}, repoReviewer, "y")).toEqual({ ".factory/roles/code-reviewer.yaml": "y" });
  // Editing the prompt of a built-in writes its role file with it.
  expect(editPrompt({}, builtinCoder, "New.\n")).toEqual({ ".factory/roles/prompts/coder.md": "New.\n", ".factory/roles/coder.yaml": role });
  expect(editPrompt({}, repoReviewer, "New.\n")).toEqual({ ".factory/roles/prompts/cr.md": "New.\n" });
});

test("M14 D169: only the files that differ from the repo are part of the change", () => {
  const view = {
    workflows: [{ path: ".factory/workflows/fast.yaml", source: "repo", yaml: "a" }, { path: ".factory/workflows/default-build.yaml", source: "built-in", yaml: "built" }],
    roles: [builtinCoder, repoReviewer],
  } as unknown as WorkflowsView;
  const current = currentFiles(view);
  expect(current[".factory/workflows/fast.yaml"]).toBe("a");
  expect(current[".factory/workflows/default-build.yaml"]).toBeUndefined();
  expect(current[".factory/roles/prompts/coder.md"]).toBeUndefined();
  expect(current[".factory/roles/prompts/cr.md"]).toBe("Review.\n");
  expect(changedFiles({
    ".factory/workflows/fast.yaml": "a", // as the repo has it: no change
    ".factory/workflows/default-build.yaml": "built", // a built-in's text: still the first copy
    ".factory/roles/code-reviewer.yaml": "new",
  }, current).map((f) => f.path)).toEqual([".factory/roles/code-reviewer.yaml", ".factory/workflows/default-build.yaml"]);
});

test("M14 D169: problems belong to the file the editor shows, or to the change", () => {
  const v: Validation = { ok: false, base_sha: "s", warnings: [], changes: [], parsed: {}, problems: [
    { path: "a.yaml", message: "bad" }, { path: "b.yaml", message: "worse" }, { message: "too many files" }] };
  expect(problemsAt(v, "a.yaml").map((p) => p.message)).toEqual(["bad"]);
  expect(otherProblems(v, ["a.yaml"]).map((p) => p.message)).toEqual(["worse", "too many files"]);
  expect(problemsAt(undefined, "a.yaml")).toEqual([]);
});

const jsonResponse = (status: number, body: unknown) => new Response(typeof body === "string" ? body : JSON.stringify(body), { status });

test("M14 D169: validation and save post the files with the base commit the editor read", async () => {
  const calls: { url: string; method?: string; body: unknown }[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => {
    calls.push({ url, method: init?.method, body: JSON.parse(String(init?.body)) });
    return jsonResponse(url.endsWith("/validate") ? 200 : 201, url.endsWith("/validate") ? { ok: true, problems: [] } : { issue_key: "wdg-9", change_request_url: "u" });
  };
  const files = [{ path: ".factory/roles/coder.yaml", content: "x" }];
  expect((await validateChange(fetchFn, "wdg", files, "abc")).ok).toBe(true);
  expect((await saveChange(fetchFn, "wdg", files, "abc", "why")).issue_key).toBe("wdg-9");
  expect(calls).toEqual([
    { url: "/api/projects/wdg/workflows/validate", method: "POST", body: { files, base_sha: "abc" } },
    { url: "/api/projects/wdg/workflows/save", method: "POST", body: { files, base_sha: "abc", message: "why" } },
  ]);
});

test("M14 D169: a refused save says why, with the problems of the change", async () => {
  const refuse = (status: number, body: unknown) => () => Promise.resolve(jsonResponse(status, body));
  const err = await saveChange(refuse(422, { error: "invalid change", problems: [{ path: "a.yaml", message: "bad" }] }), "wdg", [], "s", "").catch((e: unknown) => e);
  expect(err).toBeInstanceOf(SaveRefused);
  expect(err).toMatchObject({ status: 422, message: "invalid change", problems: [{ path: "a.yaml", message: "bad" }] });
  const stale = await saveChange(refuse(409, "a file changed on the base branch since you opened it"), "wdg", [], "s", "").catch((e: unknown) => e);
  expect(stale).toMatchObject({ status: 409, message: "a file changed on the base branch since you opened it" });
  const none = await saveChange(refuse(422, "the change leaves every file as it is\n"), "wdg", [], "s", "").catch((e: unknown) => e);
  expect(none).toMatchObject({ status: 422, message: "the change leaves every file as it is", problems: [] });
  const down = await saveChange(refuse(502, "could not write"), "wdg", [], "s", "").catch((e: unknown) => e);
  expect(down).not.toBeInstanceOf(SaveRefused);
  expect((down as Error).message).toBe("could not write");
  const bad = await validateChange(refuse(503, "the workflow editor is not available"), "wdg", [], "s").catch((e: unknown) => e);
  expect((bad as Error).message).toBe("the workflow editor is not available");
});
