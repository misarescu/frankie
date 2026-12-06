// A workflow definition's YAML as the visual editor reads and edits it (M14,
// D171). The YAML text is the one source: the flow is drawn from it, and a form
// edit rewrites just the node it touches through the `yaml` package's document
// model, so comments, key order, flow maps (`agent: { role: coder }`) and blank
// lines between steps stay as written. What a person typed in the code view and
// what the form shows never disagree because there is nothing else to disagree.
//
// What does not survive an edit: a comment inside a step that is removed goes
// with it, and a collection the form rewrites (a gate's `run` list) loses
// comments inside it. Everything outside the touched node is untouched.

import { isMap, isSeq, LineCounter, parseDocument, Scalar, YAMLMap, YAMLSeq, type Document } from "yaml";

export type StepKind = "agent" | "gate" | "action" | "parallel";

// Where a step is: the index among the top-level steps, and a branch's index
// within its parallel group.
export type StepAt = { index: number; branch?: number };

export type GateOutline = {
  type: string;
  policy?: string;
  run: string[];
  // M20 (D243): what a gate that runs the project's suites selects, in words.
  suites?: string;
  // M21 (D272): what a benchmark gate measures and keeps, in words.
  benchmark?: string;
  require?: string;
  step?: string;
  expect?: string;
  goto?: string;
  maxLoops?: number;
  // How a failure is handled when it is not a loop back: escalate, fail.
  action?: string;
};

export type StepOutline = {
  // What selects the step: its id, a branch's role when it has no id, else step-N.
  id: string;
  at: StepAt;
  kind: StepKind;
  // 1-based lines of the step in the text, for the preview and the cursor.
  line: number;
  endLine: number;
  role?: string;
  harness?: string;
  model?: string;
  budget?: string;
  timeout?: string;
  inputs?: string[];
  gate?: GateOutline;
  action?: string;
  // An action's own failure handling (the merge step's loop back).
  onFail?: { goto?: string; maxLoops?: number; action?: string };
  when?: string;
  branches?: StepOutline[];
};

// M21 (D269): `selectable` lets triage pick the workflow; its `description` is what triage reads.
export type Outline = { name: string; version: number; selectable?: boolean; description?: string; steps: StepOutline[] };

export type OutlineResult = { outline: Outline; error?: undefined } | { outline?: undefined; error: string; line?: number };

type Plain = Record<string, unknown>;

const str = (v: unknown): string | undefined => (typeof v === "string" && v !== "" ? v : undefined);
const num = (v: unknown): number | undefined => (typeof v === "number" ? v : undefined);

// suitesOf says in words which suites a gate selects: by phase, tag or name.
export function suitesOf(v: unknown): string | undefined {
  if (!v || typeof v !== "object") return undefined;
  const s = v as Plain;
  const list = (x: unknown) => (Array.isArray(x) ? x.map(String).join(", ") : "");
  if (str(s.phase)) return `the ${String(s.phase)} phase`;
  if (list(s.tags)) return `tagged ${list(s.tags)}`;
  if (list(s.names)) return `named ${list(s.names)}`;
  return undefined;
}

// benchmarkOf says in words what a benchmark gate runs and what it keeps.
function benchmarkOf(raw: Plain): string | undefined {
  if (raw.type !== "benchmark") return undefined;
  const gain = String(raw.minGain ?? 0).replace(/%$/, "");
  const metric = str(raw.metric);
  return `suite ${str(raw.suite) ?? "?"}${metric ? `, ${metric}` : ""}, ${num(raw.runs) ?? 6} runs on each side, keeps a change at least ${gain}% better (${str(raw.better) ?? "lower"} is better) and past noise`;
}

function gateOf(raw: Plain): GateOutline {
  const onFail = (raw.onFail ?? raw.sendBack) as Plain | undefined;
  return {
    type: str(raw.type) ?? "",
    policy: str(raw.policy),
    run: Array.isArray(raw.run) ? raw.run.map(String) : [],
    suites: suitesOf(raw.suites),
    benchmark: benchmarkOf(raw),
    require: str(raw.require),
    step: str(raw.step),
    expect: str(raw.expect),
    goto: str(onFail?.goto),
    maxLoops: num(onFail?.maxLoops),
    action: str(onFail?.action),
  };
}

function whenOf(raw: unknown): string | undefined {
  const w = raw as Plain | undefined;
  return w && typeof w === "object" && w.step ? `when ${String(w.step)}.${String(w.field)} is ${String(w.equals)}` : undefined;
}

function stepOf(raw: Plain, at: StepAt, line: number, endLine: number): StepOutline {
  const agent = raw.agent as Plain | undefined;
  const base = { line, endLine, at, when: whenOf(raw.when) };
  const fallback = `step-${at.index + 1}`;
  if (agent && typeof agent === "object") {
    const role = str(agent.role) ?? "";
    return {
      ...base, kind: "agent", id: str(raw.id) ?? (at.branch !== undefined ? role.split("@")[0] || fallback : fallback), role,
      harness: str(agent.harness), model: str(agent.model),
      budget: raw.budgetUSD === undefined ? undefined : String(raw.budgetUSD),
      timeout: str(raw.timeout), inputs: Array.isArray(raw.inputs) ? raw.inputs.map(String) : undefined,
    };
  }
  if (Array.isArray(raw.parallel)) {
    return {
      ...base, kind: "parallel", id: str(raw.id) ?? fallback, gate: raw.gate && typeof raw.gate === "object" ? gateOf(raw.gate as Plain) : undefined,
      branches: [],
    };
  }
  if (raw.gate && typeof raw.gate === "object") return { ...base, kind: "gate", id: str(raw.id) ?? fallback, gate: gateOf(raw.gate as Plain) };
  const onFail = raw.onFail as Plain | undefined;
  return {
    ...base, kind: "action", id: str(raw.id) ?? fallback, action: str(raw.action) ?? "",
    onFail: onFail ? { goto: str(onFail.goto), maxLoops: num(onFail.maxLoops), action: str(onFail.action) } : undefined,
  };
}

// outlineOf reads the steps of a definition from its text, as far as the text
// reads: a definition the control plane would refuse still draws. Only text that
// is not YAML at all, or has no step list, has no outline.
export function outlineOf(text: string): OutlineResult {
  const lc = new LineCounter();
  const doc = parseDocument(text, { lineCounter: lc });
  if (doc.errors.length > 0) {
    const e = doc.errors[0]!;
    return { error: e.message.split("\n")[0] ?? "the YAML does not parse", line: e.linePos?.[0].line };
  }
  const root = doc.contents;
  if (!isMap(root)) return { error: "the definition is not a YAML map" };
  const steps = root.get("steps", true);
  if (!isSeq(steps)) return { error: "the definition has no steps list" };
  const lines = (n: { range?: [number, number, number] | null } | null | undefined): [number, number] => {
    const r = n?.range;
    return r ? [lc.linePos(r[0]).line, lc.linePos(Math.max(r[0], r[1] - 1)).line] : [1, 1];
  };
  const out: StepOutline[] = [];
  steps.items.forEach((item, index) => {
    if (!isMap(item)) return;
    const raw = item.toJSON() as Plain;
    const [line, endLine] = lines(item);
    const step = stepOf(raw, { index }, line, endLine);
    const par = item.get("parallel", true);
    if (step.kind === "parallel" && isSeq(par)) {
      par.items.forEach((b, j) => {
        if (!isMap(b)) return;
        const [bl, be] = lines(b);
        step.branches!.push(stepOf(b.toJSON() as Plain, { index, branch: j }, bl, be));
      });
    }
    out.push(step);
  });
  const js = doc.toJS() as Plain;
  return { outline: { name: str(js.name) ?? "", version: num(js.version) ?? 0, selectable: js.selectable === true ? true : undefined, description: str(js.description), steps: out } };
}

// findStep looks up a step or a branch by what selects it.
export function findStep(o: Outline, id: string | undefined): StepOutline | undefined {
  if (!id) return undefined;
  for (const s of o.steps) {
    if (s.id === id) return s;
    const b = s.branches?.find((x) => x.id === id);
    if (b) return b;
  }
  return undefined;
}

// stepIds lists every id a goto, a when or a keep-step may name.
export function stepIds(o: Outline): string[] {
  return o.steps.flatMap((s) => [s.id, ...(s.branches?.map((b) => b.id) ?? [])]);
}

// rolesOf lists the roles a definition's agent steps run, without version pins.
export function rolesOf(o: Outline): string[] {
  const roles = o.steps.flatMap((s) => [s, ...(s.branches ?? [])]).flatMap((s) => (s.kind === "agent" && s.role ? [s.role.split("@")[0]!] : []));
  return [...new Set(roles)];
}

// referencesTo lists the steps that name the step id: a loop back, a `when`, or a
// preserve gate's step. Removing a step they name would leave them dangling.
export function referencesTo(o: Outline, id: string): string[] {
  const refs: string[] = [];
  const visit = (s: StepOutline) => {
    if (s.id === id) return;
    const w = s.when?.split(" ")[1]?.split(".")[0];
    if (s.gate?.goto === id || s.gate?.step === id || s.onFail?.goto === id || w === id) refs.push(s.id);
  };
  for (const s of o.steps) {
    visit(s);
    s.branches?.forEach(visit);
  }
  return refs;
}

// ---- Edits ----

// edit applies a change to the parsed document and writes it back; text that
// does not parse is returned as it is.
function edit(text: string, fn: (doc: Document.Parsed) => void): string {
  const doc = parseDocument(text);
  if (doc.errors.length > 0) return text;
  fn(doc);
  return keepStyle(text, doc.toString({ lineWidth: 0 }));
}

// The package pads every flow collection (`[ a ]`, `{ a }`); a person writes
// either. A line it rewrites that reads as one of the original's up to that
// padding is put back as the original had it, so an edit never touches a line
// it did not change, and a line that is new or edited gets the house style:
// `{ role: coder }` and `["a", "b"]`.
const unpad = (l: string) => l.replace(/([[{]) /g, "$1").replace(/ ([\]}])/g, "$1");

function keepStyle(original: string, written: string): string {
  const had = new Map<string, string>();
  for (const l of original.split("\n")) if (!had.has(unpad(l))) had.set(unpad(l), l);
  return written
    .split("\n")
    .map((l) => had.get(unpad(l)) ?? l.replace(/\[ ([^[\]]*) \]/g, "[$1]"))
    .join("\n");
}

function pathOf(at: StepAt): (string | number)[] {
  return at.branch === undefined ? ["steps", at.index] : ["steps", at.index, "parallel", at.branch];
}

function flowMap(doc: Document, value: Record<string, unknown>): YAMLMap {
  const m = doc.createNode(value) as YAMLMap;
  m.flow = true;
  return m;
}

function flowStrings(doc: Document, values: string[], quoted: boolean): YAMLSeq {
  const seq = doc.createNode(values) as YAMLSeq;
  seq.flow = true;
  if (quoted) for (const item of seq.items) if (item instanceof Scalar) item.type = "QUOTE_DOUBLE";
  return seq;
}

// setStepIn writes a value inside a step (`["agent", "model"]`, `["gate",
// "onFail", "goto"]`), creating the maps on the way, or removes it when the
// value is undefined. A map it empties is removed too, so a cleared override
// leaves no `onFail: {}` behind.
export function setStepIn(text: string, at: StepAt, sub: string[], value: string | number | string[] | undefined): string {
  return edit(text, (doc) => {
    const full = [...pathOf(at), ...sub];
    if (value === undefined || (typeof value === "string" && value === "")) {
      doc.deleteIn(full);
      for (let n = sub.length - 1; n > 0; n--) {
        const parent = doc.getIn([...pathOf(at), ...sub.slice(0, n)], true);
        if (isMap(parent) && parent.items.length === 0) doc.deleteIn([...pathOf(at), ...sub.slice(0, n)]);
      }
      return;
    }
    if (Array.isArray(value)) {
      doc.setIn(full, flowStrings(doc, value, sub.at(-1) === "run"));
      return;
    }
    doc.setIn(full, value);
  });
}

// uniqueId derives a step id from a word that no other step uses.
export function uniqueId(base: string, taken: string[]): string {
  const stem = base.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 36) || "step";
  const first = /^[a-z]/.test(stem) ? stem : `step-${stem}`;
  let id = first;
  for (let n = 2; taken.includes(id); n++) id = `${first}-${n}`;
  return id;
}

export type NewStep =
  | { kind: "agent"; role: string; harness?: string; model?: string }
  | { kind: "command-gate"; run: string[]; goto?: string }
  | { kind: "human-gate" };

// Where an added step goes by default: before the actions that end a run (the
// change request and the merge queue), which nothing may follow.
export function defaultInsertIndex(o: Outline): number {
  const end = o.steps.findIndex((s) => s.kind === "action" && (s.action === "change-request.open" || s.action === "merge-queue.enqueue"));
  return end === -1 ? o.steps.length : end;
}

// addStep inserts a step at the index among the top-level steps and returns the
// new text and the id the step got.
export function addStep(text: string, step: NewStep, index: number): { text: string; id: string } {
  const o = outlineOf(text);
  const taken = o.outline ? stepIds(o.outline) : [];
  const id = uniqueId(step.kind === "agent" ? step.role : step.kind === "command-gate" ? "checks" : "approval", taken);
  const next = edit(text, (doc) => {
    const seq = doc.get("steps", true);
    if (!isSeq(seq)) return;
    const item = new YAMLMap();
    item.set("id", id);
    if (step.kind === "agent") {
      item.set("agent", flowMap(doc, { role: step.role, ...(step.harness ? { harness: step.harness } : {}), ...(step.model ? { model: step.model } : {}) }));
    } else if (step.kind === "command-gate") {
      const gate = new YAMLMap();
      gate.set("type", "command");
      gate.set("run", flowStrings(doc, step.run, true));
      if (step.goto) gate.set("onFail", flowMap(doc, { goto: step.goto, maxLoops: 3 }));
      item.set("gate", gate);
    } else {
      const gate = new YAMLMap();
      gate.set("type", "human");
      item.set("gate", gate);
    }
    seq.items.splice(Math.min(Math.max(index, 0), seq.items.length), 0, item);
  });
  return { text: next, id };
}

// addBranch adds an agent step to a parallel group; its id is its role.
export function addBranch(text: string, groupIndex: number, role: string): string {
  const o = outlineOf(text).outline;
  const taken = o ? stepIds(o) : [];
  return edit(text, (doc) => {
    const par = doc.getIn(["steps", groupIndex, "parallel"], true);
    if (isSeq(par)) {
      const m = new YAMLMap();
      // A branch is named after its role; a second of the same role needs a name of its own.
      if (taken.includes(role)) m.set("id", uniqueId(role, taken));
      m.set("agent", flowMap(doc, { role }));
      par.items.push(m);
    }
  });
}

// removeStep deletes a step or a branch. A group's last branch cannot go on its
// own: the group needs one, so removing it removes the group.
export function removeStep(text: string, at: StepAt): string {
  return edit(text, (doc) => {
    if (at.branch !== undefined) {
      const par = doc.getIn(["steps", at.index, "parallel"], true);
      if (isSeq(par) && par.items.length > 1) {
        doc.deleteIn(pathOf(at));
        return;
      }
    }
    doc.deleteIn(["steps", at.index]);
  });
}

// ---- Where a problem is ----

const pathRE = /steps\[(\d+)\](?:\.parallel\[(\d+)\])?((?:\.[A-Za-z]+)*)/;

// problemLine says which line of the definition a problem from the control
// plane is about. Its messages name a field path (`steps[2].gate.onFail`)
// or quote the offending value; failing both the problem is about the file and
// sits on the first line.
export function problemLine(text: string, message: string): number {
  const lc = new LineCounter();
  const doc = parseDocument(text, { lineCounter: lc });
  const m = pathRE.exec(message);
  if (m && !doc.errors.length) {
    const at: (string | number)[] = ["steps", Number(m[1])];
    if (m[2] !== undefined) at.push("parallel", Number(m[2]));
    const fields = m[3]!.split(".").filter(Boolean);
    // The deepest node the path reaches.
    for (let n = fields.length; n >= 0; n--) {
      const node = doc.getIn([...at, ...fields.slice(0, n)], true) as { range?: [number, number, number] } | undefined;
      if (node?.range) return lc.linePos(node.range[0]).line;
    }
  }
  const lines = text.split("\n");
  const wholeWord = (line: string, token: string) => new RegExp(`(^|[^A-Za-z0-9._/-])${token.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&")}($|[^A-Za-z0-9._/-])`).test(line);
  // The last thing a message quotes is the offender: `step "a": no role "b"`.
  const tokens = [...message.matchAll(/"([^"]+)"|'([^']+)'|`([^`]+)`/g)].map((t) => t[1] ?? t[2] ?? t[3]!).reverse();
  // Unquoted, a model ref is the one value that looks like itself.
  tokens.push(...(message.match(/[A-Za-z][A-Za-z0-9-]*\/[A-Za-z0-9._:/-]+/g) ?? []));
  for (const token of tokens) {
    const i = lines.findIndex((l) => !l.trim().startsWith("#") && wholeWord(l, token));
    if (i >= 0) return i + 1;
  }
  return 1;
}

// stepAtLine is the top-level step whose lines hold the cursor, so the preview
// can follow it.
export function stepAtLine(o: Outline, line: number): StepOutline | undefined {
  return o.steps.find((s) => line >= s.line && line <= s.endLine);
}
