// The `.factory/` files the editor shows (M14, D171): what the repo and the
// platform have, with the draft laid over them. The code view draws it as a tree
// with M, A and D marks; the visual view lists its workflows and roles from the
// same entries; removing and creating work on the draft, never on the view.

import { outlineOf, rolesOf } from "./workflow-yaml";
import { promptRepoPath, type Drafts, type ModelOption, type WorkflowsView } from "./workflows";

export const WORKFLOWS_DIR = ".factory/workflows";
export const ROLES_DIR = ".factory/roles";

// What the control plane accepts as a workflow or role name (internal/configedit).
export const NAME_RE = /^[a-z][a-z0-9-]{0,39}$/;

export type FileKind = "workflow" | "role" | "prompt";
export type Mark = "M" | "A" | "D";

export type FileEntry = {
  path: string;
  kind: FileKind;
  // The workflow's or role's name; a prompt's file name.
  name: string;
  // The platform has a definition of this name, which a repo file replaces.
  builtin: boolean;
  // The base branch has this file.
  inRepo: boolean;
  mark?: Mark;
  // The draft's text, or the repo's, or the built-in's.
  content: string;
  removed: boolean;
  // A built-in the repo does not replace and the draft does not edit.
  greyed: boolean;
};

const nameOf = (path: string, dir: string): string | undefined => {
  const m = new RegExp(`^${dir.replace(/\./g, "\\.")}/([a-z][a-z0-9-]*)\\.yaml$`).exec(path);
  return m?.[1];
};

// What a person calls the state of a file in the draft: a built-in the draft
// copies is edited, not new.
export function stateWord(e: FileEntry): "removed" | "new" | "edited" {
  return e.removed ? "removed" : e.mark === "A" && !e.builtin ? "new" : "edited";
}

function markOf(draft: string | null | undefined, inRepo: boolean, base: string): Mark | undefined {
  if (draft === null) return inRepo ? "D" : undefined;
  if (draft === undefined) return undefined;
  if (inRepo) return draft === base ? undefined : "M";
  return "A";
}

// fileEntries lists the workflows, roles and prompts of the project: the ones the
// view has, then what the draft adds. Files the repo has come first, then the
// platform's own, each by name.
export function fileEntries(view: WorkflowsView, drafts: Drafts): FileEntry[] {
  const out: FileEntry[] = [];
  const seen = new Set<string>();
  const push = (e: Omit<FileEntry, "mark" | "content" | "removed" | "greyed">, base: string) => {
    const draft = drafts[e.path];
    seen.add(e.path);
    out.push({
      ...e, content: typeof draft === "string" ? draft : base, removed: draft === null && e.inRepo, mark: markOf(draft, e.inRepo, base),
      greyed: e.builtin && !e.inRepo && draft === undefined,
    });
  };
  for (const w of view.workflows) push({ path: w.path, kind: "workflow", name: w.name, builtin: w.builtin, inRepo: w.source === "repo" }, w.yaml);
  for (const r of view.roles) {
    push({ path: r.path, kind: "role", name: r.name, builtin: r.builtin, inRepo: r.source === "repo" }, r.yaml);
    if (r.prompt_path && r.prompt !== undefined) {
      const path = promptRepoPath(r.prompt_path);
      push({ path, kind: "prompt", name: r.prompt_path.split("/").pop() ?? r.prompt_path, builtin: r.builtin, inRepo: r.source === "repo" }, r.prompt);
    }
  }
  // What the draft makes new.
  for (const [path, draft] of Object.entries(drafts)) {
    if (seen.has(path) || typeof draft !== "string") continue;
    const w = nameOf(path, WORKFLOWS_DIR);
    const r = nameOf(path, ROLES_DIR);
    if (w) out.push({ path, kind: "workflow", name: w, builtin: false, inRepo: false, content: draft, removed: false, greyed: false, mark: "A" });
    else if (r) out.push({ path, kind: "role", name: r, builtin: false, inRepo: false, content: draft, removed: false, greyed: false, mark: "A" });
    else if (path.startsWith(`${ROLES_DIR}/`) && path.endsWith(".md")) {
      out.push({ path, kind: "prompt", name: path.split("/").pop() ?? path, builtin: false, inRepo: false, content: draft, removed: false, greyed: false, mark: "A" });
    }
  }
  const rank = (e: FileEntry) => (e.inRepo || e.mark === "A" ? 0 : 1);
  return out.sort((a, b) => rank(a) - rank(b) || a.path.localeCompare(b.path));
}

export type TreeFolder = { dir: string; depth: number; files: FileEntry[] };

// fileTree groups the entries by folder, in the order a person reads them:
// workflows, roles, then the prompts under roles.
export function fileTree(entries: FileEntry[]): TreeFolder[] {
  const order = [WORKFLOWS_DIR, ROLES_DIR];
  const dirs = new Map<string, FileEntry[]>();
  for (const e of entries) {
    const dir = e.path.slice(0, e.path.lastIndexOf("/"));
    dirs.set(dir, [...(dirs.get(dir) ?? []), e]);
  }
  return [...dirs.entries()]
    .sort(([a], [b]) => (order.indexOf(a) === -1 ? 9 : order.indexOf(a)) - (order.indexOf(b) === -1 ? 9 : order.indexOf(b)) || a.localeCompare(b))
    .map(([dir, files]) => ({ dir: dir.replace(/^\.factory\//, ""), depth: dir.split("/").length - 2, files }));
}

// What a file's text is as a person sees it now: the draft's, else the base's.
export function textOf(entries: FileEntry[], path: string): string | undefined {
  return entries.find((e) => e.path === path)?.content;
}

// The base text of a path in the view, for dropping drafts that say nothing new.
function baseTexts(view: WorkflowsView): Record<string, string> {
  const out: Record<string, string> = {};
  for (const w of view.workflows) out[w.path] = w.yaml;
  for (const r of view.roles) {
    out[r.path] = r.yaml;
    if (r.prompt_path && r.prompt !== undefined) out[promptRepoPath(r.prompt_path)] = r.prompt;
  }
  return out;
}

// settle drops what a draft says the base already says: a file edited and edited
// back is no change, and a built-in copied unchanged is not a file to write.
export function settle(view: WorkflowsView, drafts: Drafts): Drafts {
  const base = baseTexts(view);
  const out = Object.fromEntries(Object.entries(drafts).filter(([path, text]) => text === null || base[path] !== text));
  // A built-in role's file and prompt go together: a role file in the repo reads
  // its prompt from beside it, so once one of them says something new the other
  // is written too, even when it is the built-in's own text.
  for (const r of view.roles) {
    if (r.source === "repo") continue;
    const prompt = r.prompt_path ? promptRepoPath(r.prompt_path) : undefined;
    if (r.path in out || (prompt !== undefined && prompt in out)) {
      for (const p of [r.path, prompt]) if (p !== undefined && drafts[p] !== undefined) out[p] = drafts[p];
    }
  }
  return out;
}

// ---- Names ----

// checkName says what is wrong with the name of a new workflow or role, or nothing.
export function checkName(name: string, taken: string[], what: "workflow" | "role"): string | undefined {
  if (name === "") return undefined;
  if (!NAME_RE.test(name)) return "Lowercase letters, digits and dashes, starting with a letter, at most 40 characters.";
  if (taken.includes(name)) return `A ${what} called ${name} exists already.`;
  return undefined;
}

export function takenNames(entries: FileEntry[], kind: "workflow" | "role"): string[] {
  return entries.filter((e) => e.kind === kind && !e.removed).map((e) => e.name);
}

// ---- Starting points ----

// The definition a new workflow starts from: a copy of an existing one under the
// new name, or a minimal one.
export const MINIMAL_WORKFLOW = "implement, then open the change request";

export function newWorkflow(name: string, from: string | undefined, entries: FileEntry[]): string {
  const source = from ? entries.find((e) => e.kind === "workflow" && e.name === from) : undefined;
  if (!source) {
    return `name: ${name}\nversion: 1\nsteps:\n  - id: implement\n    agent: { role: coder }\n  - id: open-change-request\n    action: change-request.open\n`;
  }
  // The copy's own comments describe the copy: the header of the original does not.
  const body = source.content.split("\n");
  const first = body.findIndex((l) => l.trim() !== "" && !l.trim().startsWith("#"));
  const rest = body.slice(Math.max(first, 0)).join("\n").replace(/^name:.*$/m, `name: ${name}`).replace(/^version:.*$/m, "version: 1");
  return `# ${name}, started from a copy of ${from}.\n${rest}`;
}

export type RoleMay = "change" | "read";

// The role file a new role starts as. A role that only reads may use the tools
// that read, and reports a verdict like the platform's reviewers do.
export function newRoleYaml(name: string, may: RoleMay, harness: string, model: string): string {
  const lines = [`name: ${name}`, "version: 1", `system_prompt_file: prompts/${name}.md`];
  if (harness) lines.push(`default_harness: ${harness}`);
  if (model) lines.push(`default_model: ${model}`);
  if (may === "read") lines.push("allowed_tools: [read, grep, glob, bash:readonly]", "output_contract:", "  schema: review-verdict");
  return `${lines.join("\n")}\n`;
}

// A prompt the server accepts (it refuses an empty file), for a role that starts
// from nothing.
export function starterPrompt(name: string, may: RoleMay): string {
  return may === "read"
    ? `You are the ${name} role. You read the change and report what you find; you do not edit files.\n`
    : `You are the ${name} role. Describe the work you do, what you may touch and what you report back.\n`;
}

// createRole puts a new role and its prompt in the draft.
export function createRole(drafts: Drafts, name: string, may: RoleMay, harness: string, model: string, prompt: string): Drafts {
  return { ...drafts, [`${ROLES_DIR}/${name}.yaml`]: newRoleYaml(name, may, harness, model), [`${ROLES_DIR}/prompts/${name}.md`]: prompt };
}

// The tools of a role as its YAML names them, "all tools" when it lists none.
export function toolsOf(yaml: string): string[] {
  const m = /^allowed_tools:[ \t]*\[(.*)\]/m.exec(yaml);
  if (m) return m[1]!.split(",").map((t) => t.trim()).filter(Boolean);
  const block = /^allowed_tools:[ \t]*\n((?:[ \t]+-.*\n?)+)/m.exec(yaml);
  return block ? block[1]!.split("\n").map((l) => l.replace(/^[ \t]*-[ \t]*/, "").trim()).filter(Boolean) : [];
}

// Whether a role may change the repository: one with no tool list may do anything,
// one with a list may unless every tool only reads.
export function mayChange(tools: string[]): boolean {
  return tools.length === 0 || tools.some((t) => !["read", "grep", "glob", "bash:readonly"].includes(t));
}

// Where a role's prompt is, by the path its YAML names it with.
export function promptOf(yaml: string): string | undefined {
  const m = /^system_prompt_file:[ \t]*["']?([^\s"'#]+)/m.exec(yaml);
  return m ? `${ROLES_DIR}/${m[1]}` : undefined;
}

// ---- Removing ----

export type Removal =
  // Nothing to remove, and why: a built-in the repo does not replace.
  | { kind: "none"; reason: string }
  // Something still uses it: the reason says what.
  | { kind: "blocked"; reason: string }
  // remove: the repo's own file goes; reset: the repo's copy goes and the
  // built-in runs again; discard: it was only in the draft.
  | { kind: "remove" | "reset" | "discard"; files: string[]; note: string };

// filesOf are the files that make up a workflow or a role: its definition and,
// for a role, the prompt its YAML names.
export function filesOf(entries: FileEntry[], kind: "workflow" | "role", name: string): string[] {
  const e = entries.find((x) => x.kind === kind && x.name === name);
  if (!e) return [];
  const prompt = kind === "role" ? promptOf(e.content) : undefined;
  return prompt && entries.some((x) => x.path === prompt) ? [e.path, prompt] : [e.path];
}

// usersOf lists the workflows, by name, whose steps run the role, as the draft
// would leave them.
export function usersOf(entries: FileEntry[], role: string): string[] {
  return entries
    .filter((e) => e.kind === "workflow" && !e.removed)
    .filter((e) => {
      const o = outlineOf(e.content).outline;
      return o !== undefined && rolesOf(o).includes(role);
    })
    .map((e) => e.name);
}

// removalOf says whether a workflow or role can be removed, and which files go.
// The control plane checks the same on every change (a role a workflow still
// runs, a workflow the project still names), so this only tells a person at once.
export function removalOf(view: WorkflowsView, entries: FileEntry[], kind: "workflow" | "role", name: string): Removal {
  const e = entries.find((x) => x.kind === kind && x.name === name);
  if (!e) return { kind: "none", reason: `There is no ${kind} called ${name}.` };
  if (e.removed) return { kind: "none", reason: "Its removal is part of your change." };
  const word = kind === "workflow" ? "definition" : "role";
  const files = filesOf(entries, kind, name);
  if (!e.inRepo && e.builtin) {
    const used = kind === "workflow" ? view.workflows.find((w) => w.name === name)?.used_for ?? [] : [];
    return { kind: "none", reason: `Built in to Frankie${used.length > 0 ? `, run for ${used.join(", ")}` : ""}: the platform's own ${word} cannot be removed. Edit it to give this project its own copy.` };
  }
  if (e.inRepo && e.builtin) {
    return { kind: "reset", files, note: `Deletes the repo's copy; the built-in ${word} runs again.` };
  }
  // The repo's own, or one the draft makes.
  const users = kind === "role" ? usersOf(entries, name) : [];
  if (users.length > 0) return { kind: "blocked", reason: `${users.join(", ")} still ${users.length === 1 ? "runs" : "run"} it. Remove or change those steps first.` };
  if (kind === "workflow") {
    const used = view.workflows.find((w) => w.name === name)?.used_for ?? [];
    if (e.inRepo && used.length > 0) return { kind: "blocked", reason: `${used.join(", ")} still ${used.length === 1 ? "runs" : "run"} it, as .factory/config.yaml says. Name another workflow there first.` };
  }
  return e.inRepo ? { kind: "remove", files, note: `Deletes ${files.join(" and ")}.` } : { kind: "discard", files, note: "It only exists in your change; this drops it." };
}

// applyRemoval puts a removal in the draft: files the repo has are marked to go,
// files only the draft has are dropped.
export function applyRemoval(drafts: Drafts, entries: FileEntry[], removal: Removal): Drafts {
  if (removal.kind === "none" || removal.kind === "blocked") return drafts;
  const next = { ...drafts };
  for (const path of removal.files) {
    if (entries.find((e) => e.path === path)?.inRepo) next[path] = null;
    else delete next[path];
  }
  return next;
}

// restore undoes the removal of a file, and the removal of the files that go with it.
export function restore(drafts: Drafts, paths: string[]): Drafts {
  const next = { ...drafts };
  for (const p of paths) if (next[p] === null) delete next[p];
  return next;
}

// ---- Models for a harness ----

// modelLabel is what a picker calls a model: its label, else its id.
export function modelLabel(m: ModelOption): string {
  return m.label || m.model;
}
