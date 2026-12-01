import { expect, test } from "bun:test";
import {
  applyRemoval, checkName, createRole, fileEntries, fileTree, filesOf, mayChange, newRoleYaml, newWorkflow, promptOf, removalOf, restore, settle, takenNames, toolsOf, usersOf,
} from "./workflow-files";
import { outlineOf, findStep } from "./workflow-yaml";
import { changedFiles, currentFiles, type RoleItem, type WorkflowItem, type WorkflowsView } from "./workflows";

const buildYaml = "# The default.\nname: default-build\nversion: 2\nsteps:\n  - id: implement\n    agent: { role: coder }\n  - id: review\n    parallel:\n      - agent: { role: code-reviewer }\n    gate: { type: agent-verdict, require: all }\n";
const fastYaml = "name: fast\nversion: 1\nsteps:\n  - id: write\n    agent: { role: scribe }\n";

const wf = (name: string, source: "repo" | "built-in", builtin: boolean, yaml: string, used_for: string[] = []): WorkflowItem =>
  ({ name, path: `.factory/workflows/${name}.yaml`, source, builtin, yaml, roles: [], used_for });
const role = (name: string, source: "repo" | "built-in", builtin: boolean, extra = ""): RoleItem => ({
  name, path: `.factory/roles/${name}.yaml`, source, builtin, yaml: `name: ${name}\nversion: 1\nsystem_prompt_file: prompts/${name}.md\n${extra}`,
  prompt_path: `prompts/${name}.md`, prompt: `Be ${name}.\n`, used_by: [],
});

const view = {
  repository: "acme/app", base_branch: "main", base_sha: "s", harnesses: [], role_tools: [], output_contracts: [], default_harness: "claude-code",
  workflows: [
    wf("default-build", "built-in", true, buildYaml, ["issues"]),
    wf("fast", "repo", false, fastYaml, ["bug issues"]),
    wf("config-change", "repo", true, "name: config-change\nversion: 1\nsteps: []\n", ["issues labelled config-change"]),
    wf("bug-fix", "built-in", true, "name: bug-fix\nversion: 1\nsteps: []\n", ["issues labelled bug"]),
    wf("spare", "repo", false, fastYaml.replace("fast", "spare").replace("scribe", "coder")),
  ],
  roles: [role("coder", "built-in", true), role("code-reviewer", "built-in", true), role("scribe", "repo", false), role("unused", "repo", false), role("coder-copy", "repo", true)],
} as unknown as WorkflowsView;

test("M14 D171: the tree marks what the draft modifies, adds and deletes, and greys the platform's own files", () => {
  const drafts = {
    ".factory/workflows/fast.yaml": fastYaml + "# edited\n",
    ".factory/workflows/default-build.yaml": buildYaml + "# a copy of the built-in\n",
    ".factory/workflows/release-check.yaml": "name: release-check\n",
    ".factory/roles/unused.yaml": null,
    ".factory/roles/prompts/release-checker.md": "Check releases.\n",
  };
  const entries = fileEntries(view, drafts);
  const by = (path: string) => entries.find((e) => e.path === path)!;
  expect(by(".factory/workflows/fast.yaml")).toMatchObject({ mark: "M", inRepo: true, greyed: false });
  // A built-in the draft edits becomes the repo's file to add.
  expect(by(".factory/workflows/default-build.yaml")).toMatchObject({ mark: "A", inRepo: false, builtin: true, greyed: false });
  expect(by(".factory/workflows/bug-fix.yaml")).toMatchObject({ mark: undefined, greyed: true });
  expect(by(".factory/workflows/release-check.yaml")).toMatchObject({ mark: "A", kind: "workflow", name: "release-check" });
  expect(by(".factory/roles/unused.yaml")).toMatchObject({ mark: "D", removed: true });
  expect(by(".factory/roles/prompts/release-checker.md")).toMatchObject({ mark: "A", kind: "prompt" });
  expect(by(".factory/roles/prompts/coder.md")).toMatchObject({ kind: "prompt", greyed: true, content: "Be coder.\n" });
  // The repo's files, and the draft's new ones, come before the platform's.
  const names = entries.filter((e) => e.kind === "workflow").map((e) => e.name);
  expect(names.indexOf("fast")).toBeLessThan(names.indexOf("bug-fix"));
  expect(names.indexOf("release-check")).toBeLessThan(names.indexOf("bug-fix"));
  const tree = fileTree(entries);
  expect(tree.map((f) => [f.dir, f.depth])).toEqual([["workflows", 0], ["roles", 0], ["roles/prompts", 1]]);
});

test("M14 D171: a draft that says what the base says is no change", () => {
  const drafts = { ".factory/workflows/default-build.yaml": buildYaml, ".factory/workflows/fast.yaml": fastYaml + "x", ".factory/roles/unused.yaml": null };
  expect(settle(view, drafts)).toEqual({ ".factory/workflows/fast.yaml": fastYaml + "x", ".factory/roles/unused.yaml": null });
});

test("M14 D171: a built-in role's copy keeps its prompt beside it once either says something new", () => {
  const coder = ".factory/roles/coder.yaml";
  const prompt = ".factory/roles/prompts/coder.md";
  const base = view.roles[0]!;
  // Neither says anything new: nothing to write.
  expect(settle(view, { [coder]: base.yaml, [prompt]: base.prompt! })).toEqual({});
  // The role file changed: the prompt's own text goes with it.
  expect(settle(view, { [coder]: base.yaml + "default_budget_usd: 3\n", [prompt]: base.prompt! })).toEqual({ [coder]: base.yaml + "default_budget_usd: 3\n", [prompt]: base.prompt! });
  // Only the prompt changed: the role file goes with it.
  expect(settle(view, { [coder]: base.yaml, [prompt]: "Mine.\n" })).toEqual({ [coder]: base.yaml, [prompt]: "Mine.\n" });
});

test("M14 D171: names are checked against the workflows and roles that exist, removed ones excepted", () => {
  const drafts = { ".factory/workflows/spare.yaml": null };
  const entries = fileEntries(view, drafts);
  const taken = takenNames(entries, "workflow");
  expect(taken).toContain("default-build");
  expect(taken).not.toContain("spare");
  expect(checkName("", taken, "workflow")).toBeUndefined();
  expect(checkName("Bad Name", taken, "workflow")).toContain("Lowercase");
  expect(checkName("9x", taken, "workflow")).toContain("starting with a letter");
  expect(checkName("fast", taken, "workflow")).toBe("A workflow called fast exists already.");
  expect(checkName("release-check", taken, "workflow")).toBeUndefined();
  expect(checkName("coder", takenNames(entries, "role"), "role")).toBe("A role called coder exists already.");
  expect(checkName("a".repeat(41), [], "role")).toContain("40");
});

test("M14 D171: a new workflow is a renamed copy of one that exists, or a minimal definition", () => {
  const entries = fileEntries(view, {});
  const copy = newWorkflow("release-check", "default-build", entries);
  expect(copy).toBe("# release-check, started from a copy of default-build.\nname: release-check\nversion: 1\n" + buildYaml.split("version: 2\n")[1]);
  expect(outlineOf(copy).outline?.name).toBe("release-check");
  // The copy is of what the draft says now.
  expect(newWorkflow("x", "fast", fileEntries(view, { ".factory/workflows/fast.yaml": fastYaml.replace("scribe", "coder") }))).toContain("role: coder");
  const minimal = newWorkflow("tiny", undefined, entries);
  const o = outlineOf(minimal).outline!;
  expect(o.name).toBe("tiny");
  expect(o.steps.map((s) => s.id)).toEqual(["implement", "open-change-request"]);
  expect(findStep(o, "implement")?.role).toBe("coder");
});

test("M14 D171: a new role is a role file and its prompt; one that only reads gets the reading tools and a verdict", () => {
  expect(newRoleYaml("scout", "change", "", "")).toBe("name: scout\nversion: 1\nsystem_prompt_file: prompts/scout.md\n");
  const read = newRoleYaml("auditor", "read", "opencode", "openrouter/openai/gpt-5.6-luna");
  expect(read).toBe("name: auditor\nversion: 1\nsystem_prompt_file: prompts/auditor.md\ndefault_harness: opencode\ndefault_model: openrouter/openai/gpt-5.6-luna\nallowed_tools: [read, grep, glob, bash:readonly]\noutput_contract:\n  schema: review-verdict\n");
  expect(toolsOf(read)).toEqual(["read", "grep", "glob", "bash:readonly"]);
  expect(toolsOf("allowed_tools:\n  - read\n  - grep\n")).toEqual(["read", "grep"]);
  expect(toolsOf(newRoleYaml("x", "change", "", ""))).toEqual([]);
  expect(mayChange(toolsOf(read))).toBe(false);
  expect(mayChange([])).toBe(true);
  expect(mayChange(["read", "grep", "edit", "write"])).toBe(true);
  expect(promptOf(read)).toBe(".factory/roles/prompts/auditor.md");
  const drafts = createRole({}, "auditor", "read", "", "", "Audit.\n");
  expect(Object.keys(drafts).sort()).toEqual([".factory/roles/auditor.yaml", ".factory/roles/prompts/auditor.md"]);
  expect(changedFiles(drafts, currentFiles(view)).map((f) => f.path)).toEqual([".factory/roles/auditor.yaml", ".factory/roles/prompts/auditor.md"]);
});

test("M14 D171: a role a workflow runs cannot be removed, an unused one can, with its prompt", () => {
  const entries = fileEntries(view, {});
  expect(usersOf(entries, "scribe")).toEqual(["fast"]);
  expect(usersOf(entries, "coder")).toEqual(["spare", "default-build"]);
  const blocked = removalOf(view, entries, "role", "scribe");
  expect(blocked).toEqual({ kind: "blocked", reason: "fast still runs it. Remove or change those steps first." });
  const ok = removalOf(view, entries, "role", "unused");
  expect(ok).toMatchObject({ kind: "remove", files: [".factory/roles/unused.yaml", ".factory/roles/prompts/unused.md"] });
  const drafts = applyRemoval({}, entries, ok);
  expect(drafts).toEqual({ ".factory/roles/unused.yaml": null, ".factory/roles/prompts/unused.md": null });
  expect(changedFiles(drafts, currentFiles(view)).map((f) => [f.path, f.delete])).toEqual([[".factory/roles/prompts/unused.md", true], [".factory/roles/unused.yaml", true]]);
  // The removal shows up as removed entries, and can be taken back.
  expect(removalOf(view, fileEntries(view, drafts), "role", "unused")).toEqual({ kind: "none", reason: "Its removal is part of your change." });
  expect(restore(drafts, filesOf(fileEntries(view, drafts), "role", "unused"))).toEqual({});
  // Once the workflow that runs it goes too, the role can follow.
  const both = applyRemoval({}, entries, { kind: "remove", files: [".factory/workflows/fast.yaml"], note: "" });
  expect(removalOf(view, fileEntries(view, both), "role", "scribe").kind).toBe("remove");
});

test("M14 D171: a repo copy of a built-in is reset, a built-in alone cannot go, a workflow the project names is kept", () => {
  const entries = fileEntries(view, {});
  expect(removalOf(view, entries, "role", "coder-copy")).toMatchObject({ kind: "reset", files: [".factory/roles/coder-copy.yaml", ".factory/roles/prompts/coder-copy.md"] });
  expect(removalOf(view, entries, "workflow", "config-change")).toMatchObject({ kind: "reset", files: [".factory/workflows/config-change.yaml"] });
  const builtin = removalOf(view, entries, "workflow", "default-build");
  expect(builtin).toMatchObject({ kind: "none" });
  expect(builtin.kind === "none" && builtin.reason).toContain("run for issues");
  expect(removalOf(view, entries, "workflow", "bug-fix")).toMatchObject({ kind: "none" });
  expect(removalOf(view, entries, "role", "coder")).toMatchObject({ kind: "none" });
  const named = removalOf(view, entries, "workflow", "fast");
  expect(named).toEqual({ kind: "blocked", reason: "bug issues still runs it, as .factory/config.yaml says. Name another workflow there first." });
  expect(removalOf(view, entries, "workflow", "spare")).toMatchObject({ kind: "remove", files: [".factory/workflows/spare.yaml"] });
  expect(removalOf(view, entries, "workflow", "nothing")).toMatchObject({ kind: "none" });
});

test("M14 D171: something only the draft has is discarded, not deleted", () => {
  const drafts = createRole({}, "scout", "change", "", "", "Scout.\n");
  const entries = fileEntries(view, drafts);
  const r = removalOf(view, entries, "role", "scout");
  expect(r).toMatchObject({ kind: "discard", files: [".factory/roles/scout.yaml", ".factory/roles/prompts/scout.md"] });
  expect(applyRemoval(drafts, entries, r)).toEqual({});
  // A new role a new workflow runs is not free to discard.
  const used = { ...drafts, ".factory/workflows/scouting.yaml": "name: scouting\nversion: 1\nsteps:\n  - id: s\n    agent: { role: scout }\n" };
  expect(removalOf(view, fileEntries(view, used), "role", "scout")).toMatchObject({ kind: "blocked" });
});
