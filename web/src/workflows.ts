// The workflow and role editor (M14, D169): what GET
// /api/projects/{project}/workflows returns, the checks and the save a member
// makes, and the pure helpers the page draws with: the step graph of a
// definition, a role's fields read from and written to its YAML, and the
// models a harness can use.

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type Harness = {
  name: string;
  available: boolean;
  // The gateway APIs the harness speaks; they decide the models it can use (D48).
  apis: string[];
  lacks?: string[];
  default?: boolean;
};

// A step of a definition as the control plane parses it, every default explicit
// (internal/config's Workflow; its JSON form is part of recorded histories).
export type Step = {
  id?: string;
  agent?: { role: string; harness?: string; model?: string };
  inputs?: string[];
  timeout?: string;
  budgetUSD?: number;
  parallel?: Step[];
  gate?: {
    type: string;
    policy?: string;
    onFail?: { action?: string; goto?: string; maxLoops?: number };
    run?: string[];
    require?: string;
    step?: string;
    expect?: string;
  };
  action?: string;
  onFail?: { action?: string; goto?: string; maxLoops?: number };
  when?: { step: string; field: string; equals: unknown };
};

export type ParsedWorkflow = { name: string; version: number; steps: Step[] };

export type WorkflowItem = {
  name: string;
  path: string;
  source: "repo" | "built-in";
  builtin: boolean;
  yaml: string;
  parsed?: ParsedWorkflow;
  error?: string;
  roles: string[];
  used_for: string[];
};

export type RoleFields = {
  name: string;
  version: number;
  default_model?: string;
  default_harness?: string;
  default_budget_usd?: number;
  allowed_tools?: string[];
  output_contract?: string;
};

export type RoleItem = {
  name: string;
  path: string;
  source: "repo" | "built-in";
  builtin: boolean;
  yaml: string;
  prompt_path?: string;
  prompt?: string;
  parsed?: RoleFields;
  error?: string;
  used_by: string[];
};

export type WorkflowsView = {
  repository: string;
  base_branch: string;
  base_sha: string;
  workflows: WorkflowItem[];
  roles: RoleItem[];
  incomplete?: boolean;
  harnesses: Harness[];
  role_tools: string[];
  output_contracts: string[];
  default_harness: string;
};

// A file of a proposed change.
export type ChangeFile = { path: string; content: string };

export type Problem = { path?: string; message: string };

export type Parsed = { workflow?: ParsedWorkflow; role?: RoleFields };

export type Validation = {
  ok: boolean;
  base_sha: string;
  problems: Problem[];
  warnings: string[];
  changes: { path: string; action: "add" | "modify" | "delete" }[];
  parsed: Record<string, Parsed>;
};

export type Saved = {
  issue_key: string;
  branch: string;
  commit_sha: string;
  change_request: number;
  change_request_url: string;
  changes: { path: string; action: string }[];
};

// SaveRefused is a save the control plane refused: what is wrong with the
// change (422, with its problems) or that a file moved under the editor (409).
export class SaveRefused extends Error {
  constructor(message: string, readonly status: number, readonly problems: Problem[] = []) {
    super(message);
  }
}

const enc = encodeURIComponent;

function post(fetchFn: Fetch, url: string, body: unknown): Promise<Response> {
  return fetchFn(url, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

// validateChange checks a proposed change against the base branch without
// writing it. The answer is a result either way; only a failed call throws.
export async function validateChange(fetchFn: Fetch, project: string, files: ChangeFile[], baseSHA: string): Promise<Validation> {
  const r = await post(fetchFn, `/api/projects/${enc(project)}/workflows/validate`, { files, base_sha: baseSHA });
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as Validation;
}

// saveChange writes a change to a branch and opens its change request.
export async function saveChange(fetchFn: Fetch, project: string, files: ChangeFile[], baseSHA: string, message: string): Promise<Saved> {
  const r = await post(fetchFn, `/api/projects/${enc(project)}/workflows/save`, { files, base_sha: baseSHA, message });
  if (r.status === 422) {
    const text = await r.text();
    try {
      const body = JSON.parse(text) as { error?: string; problems?: Problem[] };
      throw new SaveRefused(body.error ?? "the change does not pass its checks", 422, body.problems ?? []);
    } catch (e) {
      if (e instanceof SaveRefused) throw e;
    }
    throw new SaveRefused(text.trim() || "the change does not pass its checks", 422);
  }
  if (r.status === 409) throw new SaveRefused((await r.text()).trim() || "a file changed since you opened it", 409);
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as Saved;
}

// ---- Models ----

// One model the platform serves (GET /api/models, D166): the ref a definition
// names, the id the gateway serves it under, its provider's name and kind, and
// the API that provider speaks, which decides the harnesses that can use it (D48).
export type ModelOption = { ref: string; model: string; label?: string; provider: string; kind: string; api: string };

// What GET /api/models answers: the served models and the platform default ref.
export type ModelCatalog = { models: ModelOption[]; default: string };

// modelsFor lists the models a harness can use, grouped by provider and sorted;
// without a harness every model counts. A harness it does not know speaks any API.
export function modelsFor(models: ModelOption[], harness: Harness | undefined): { provider: string; models: ModelOption[] }[] {
  const usable = models.filter((m) => !harness || harness.apis.includes(m.api));
  const byProvider = new Map<string, ModelOption[]>();
  for (const m of usable) byProvider.set(m.provider, [...(byProvider.get(m.provider) ?? []), m]);
  return [...byProvider.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([provider, ms]) => ({ provider, models: ms.sort((a, b) => a.ref.localeCompare(b.ref)) }));
}

// ---- Role fields in the YAML ----

export type RoleSetting = "default_harness" | "default_model" | "default_budget_usd";

// roleSetting reads a top-level scalar of a role file: what its form shows.
export function roleSetting(yaml: string, key: RoleSetting): string {
  const m = new RegExp(`^${key}:[ \\t]*(.*?)[ \\t]*(?:#.*)?$`, "m").exec(yaml);
  return (m?.[1] ?? "").replace(/^(["'])(.*)\1$/, "$2");
}

// setRoleSetting writes a top-level scalar of a role file, in place when it is
// there and before the output contract (else at the end) when it is new; an
// empty value removes the line. Everything else, comments included, stays.
export function setRoleSetting(yaml: string, key: RoleSetting, value: string): string {
  const line = new RegExp(`^${key}:.*$`, "m");
  const v = value.trim();
  if (line.test(yaml)) {
    return v === "" ? yaml.replace(new RegExp(`^${key}:.*\\n?`, "m"), "") : yaml.replace(line, `${key}: ${v}`);
  }
  if (v === "") return yaml;
  const entry = `${key}: ${v}\n`;
  const contract = /^output_contract:/m.exec(yaml);
  if (contract) return yaml.slice(0, contract.index) + entry + yaml.slice(contract.index);
  return (yaml.endsWith("\n") ? yaml : yaml + "\n") + entry;
}

// ---- The step graph ----

export type GraphNode = {
  id: string;
  kind: "agent" | "gate" | "action" | "parallel";
  // What the node is: the role of an agent step, the type of a gate, the action.
  title: string;
  // Lines under the title: harness and model, the gate's commands, its policy.
  detail: string[];
  // Where a failure goes back to, and how many times.
  loop?: { to: string; max: number };
  // A parallel group's branches, with its trailing gate as the node's own gate.
  branches?: GraphNode[];
  gate?: GraphNode;
  // The step runs only when an earlier step's result says so.
  when?: string;
};

function loopOf(o?: { action?: string; goto?: string; maxLoops?: number }): GraphNode["loop"] {
  return o?.action === "goto" && o.goto ? { to: o.goto, max: o.maxLoops ?? 0 } : undefined;
}

function nodeOf(s: Step, i: number): GraphNode {
  const id = s.id ?? `step-${i + 1}`;
  const when = s.when ? `when ${s.when.step}.${s.when.field} is ${String(s.when.equals)}` : undefined;
  if (s.agent) {
    const detail = [[s.agent.harness, s.agent.model].filter(Boolean).join(" · ")].filter(Boolean);
    if (s.budgetUSD) detail.push(`budget $${s.budgetUSD}`);
    return { id, kind: "agent", title: s.agent.role, detail, when };
  }
  if (s.parallel) {
    const node: GraphNode = { id, kind: "parallel", title: "in parallel", detail: [], branches: s.parallel.map((b, j) => nodeOf(b, j)), when };
    if (s.gate) node.gate = nodeOf({ ...s, parallel: undefined, id: `${id}-gate` }, i);
    return node;
  }
  if (s.gate) {
    const g = s.gate;
    const detail = [g.policy && g.policy !== "blocking" ? g.policy : "", g.run?.join(" · ") ?? "", g.require ? `require ${g.require}` : "", g.step ? `keeps ${g.step}` : ""].filter(Boolean);
    return { id, kind: "gate", title: `${g.type} gate`, detail, loop: loopOf(g.onFail), when };
  }
  return { id, kind: "action", title: s.action ?? "action", detail: [], loop: loopOf(s.onFail), when };
}

// graphOf turns a parsed definition into the nodes the page draws, in order.
export function graphOf(w: ParsedWorkflow): GraphNode[] {
  return w.steps.map(nodeOf);
}

// ---- A draft change ----

// Where a role's prompt is in the repo: beside the role file, by the path the
// role names it with.
export function promptRepoPath(promptPath: string): string {
  return `.factory/roles/${promptPath}`;
}

// A draft is the files a person edited, by path.
export type Drafts = Record<string, string>;

// changedFiles lists the draft's files that differ from what the repo has.
export function changedFiles(drafts: Drafts, current: Record<string, string | undefined>): ChangeFile[] {
  return Object.entries(drafts)
    .filter(([path, content]) => current[path] !== content)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([path, content]) => ({ path, content }));
}

// currentFiles maps the paths the page edits to what runs resolve now: a repo
// file's text, or nothing for a built-in the repo does not replace yet.
export function currentFiles(view: WorkflowsView): Record<string, string | undefined> {
  const out: Record<string, string | undefined> = {};
  for (const w of view.workflows) out[w.path] = w.source === "repo" ? w.yaml : undefined;
  for (const r of view.roles) {
    out[r.path] = r.source === "repo" ? r.yaml : undefined;
    if (r.prompt_path) out[promptRepoPath(r.prompt_path)] = r.source === "repo" ? r.prompt : undefined;
  }
  return out;
}

// editRole writes a new YAML of a role into the draft. A built-in role's own
// file does not exist in the repo yet, and its prompt is read from beside it, so
// the first edit puts the built-in prompt in the draft too (D169).
export function editRole(drafts: Drafts, role: RoleItem, yaml: string): Drafts {
  const next = { ...drafts, [role.path]: yaml };
  if (role.prompt_path && role.prompt !== undefined) {
    const p = promptRepoPath(role.prompt_path);
    if (next[p] === undefined && role.source === "built-in") next[p] = role.prompt;
  }
  return next;
}

// editPrompt writes a new prompt of a role into the draft, with its role file
// beside it when the role is a built-in one.
export function editPrompt(drafts: Drafts, role: RoleItem, prompt: string): Drafts {
  if (!role.prompt_path) return drafts;
  const next = { ...drafts, [promptRepoPath(role.prompt_path)]: prompt };
  if (next[role.path] === undefined && role.source === "built-in") next[role.path] = role.yaml;
  return next;
}

// problemsAt are the problems of one file of the change.
export function problemsAt(v: Validation | undefined, path: string): Problem[] {
  return v?.problems.filter((p) => p.path === path) ?? [];
}

// otherProblems are the problems of files that are not the ones listed, or of
// the change as a whole.
export function otherProblems(v: Validation | undefined, shown: string[]): Problem[] {
  return v?.problems.filter((p) => !p.path || !shown.includes(p.path)) ?? [];
}

// changeLine words one file of a change for the save panel.
export function changeLine(c: { path: string; action: string }): string {
  return `${c.action} ${c.path}`;
}
