import { Trash2Icon } from "lucide-react";
import { useEffect, useId, useState, type ReactNode } from "react";
import { ModelListbox } from "@/components/app/model-listbox";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Stepper } from "@/components/ui/stepper";
import { Textarea } from "@/components/ui/textarea";
import { setStepIn, type StepOutline } from "@/workflow-yaml";
import type { Harness, ModelCatalog } from "@/workflows";

const selectClass =
  "h-9 w-full min-w-0 border border-edge bg-card px-2.5 text-[13px] disabled:cursor-not-allowed disabled:opacity-50";

// The inputs an agent step may be given (internal/config's stepInputs); a step
// that names none gets them all.
const INPUTS: { value: string; label: string }[] = [
  { value: "spec", label: "spec" },
  { value: "acceptance_criteria", label: "acceptance criteria" },
  { value: "diff", label: "diff" },
  { value: "feedback", label: "feedback" },
  { value: "findings", label: "findings" },
];

function Field({ label, hint, children, htmlFor, labelId }: { label: string; hint?: ReactNode; children: ReactNode; htmlFor?: string; labelId?: string }) {
  return (
    <div className="space-y-1.5">
      <label htmlFor={htmlFor} id={labelId} className="block text-[12.5px] font-medium">{label}</label>
      {children}
      {hint && <p className="text-xs text-muted-fg">{hint}</p>}
    </div>
  );
}

// A number the form edits: what is typed stays as typed ("2." on the way to
// "2.5") and only a whole number reaches the YAML.
function NumberField({ value, onCommit, id, ...rest }: { value: string; onCommit: (v: number | undefined) => void; id: string; disabled: boolean; placeholder?: string; min?: number; max?: number; step?: string; prefix?: string }) {
  const [local, setLocal] = useState(value);
  useEffect(() => { setLocal((l) => (Number.parseFloat(l) === Number.parseFloat(value) || (l === "" && value === "") ? l : value)); }, [value]);
  return (
    <div className="flex h-9 items-center gap-1.5 rounded-md border border-line bg-card px-2.5 focus-within:outline-2 focus-within:outline-ring">
      {rest.prefix && <span className="text-muted-fg">{rest.prefix}</span>}
      <input id={id} type="text" inputMode="decimal" value={local} disabled={rest.disabled} placeholder={rest.placeholder}
        className="min-w-0 flex-1 bg-transparent text-[13px] outline-none disabled:cursor-not-allowed disabled:opacity-50"
        onChange={(e) => {
          setLocal(e.target.value);
          const t = e.target.value.trim();
          if (t === "") onCommit(undefined);
          else if (/^\d+(\.\d+)?$/.test(t)) onCommit(Number(t));
        }} />
    </div>
  );
}

function CommandsField({ run, onCommit, disabled, id }: { run: string[]; onCommit: (run: string[]) => void; disabled: boolean; id: string }) {
  const [local, setLocal] = useState(run.join("\n"));
  useEffect(() => { setLocal((l) => (l.split("\n").filter((x) => x.trim()).join("\n") === run.join("\n") ? l : run.join("\n"))); }, [run]);
  return (
    <Textarea id={id} rows={3} spellCheck={false} value={local} disabled={disabled} className="mono text-xs leading-5" wrap="off"
      onChange={(e) => { setLocal(e.target.value); onCommit(e.target.value.split("\n").map((l) => l.trim()).filter(Boolean)); }} />
  );
}

// StepInspector edits the step selected in the flow: its role, harness, model,
// budget and inputs for an agent, its commands and loop for a gate. Every field
// writes the YAML (setStepIn), which the flow and the code view both read.
export function StepInspector({ step, parent, text, onText, roles, roleDefault, harnesses, defaultHarness, models, earlier, writable, removeBlock, onRemove, onAddBranch }: {
  step: StepOutline;
  // The group a branch belongs to.
  parent?: StepOutline;
  text: string;
  onText: (next: string) => void;
  roles: string[];
  // What a role runs with when a step says nothing: its harness and model.
  roleDefault: (role: string) => { harness: string; model: string };
  harnesses: Harness[];
  defaultHarness: string;
  models: ModelCatalog | null;
  // The ids a gate may send a failure back to: the steps before it.
  earlier: string[];
  writable: boolean;
  removeBlock?: string;
  onRemove: () => void;
  onAddBranch: (group: StepOutline) => void;
}) {
  const id = useId();
  const set = (sub: string[], v: string | number | string[] | undefined) => onText(setStepIn(text, step.at, sub, v));
  const dis = !writable;
  const kindWord = step.kind === "agent" ? "Agent step" : step.kind === "gate" ? "Gate" : step.kind === "parallel" ? "Parallel group" : "Action";
  const where = parent ? <> in <span className="mono">{parent.id}</span></> : null;
  const fallback = step.role ? roleDefault(step.role.split("@")[0]!) : { harness: "", model: "" };
  const harnessName = step.harness || fallback.harness || defaultHarness;
  const harness = harnesses.find((h) => h.name === harnessName);
  const inputs = step.inputs ?? INPUTS.map((i) => i.value);
  const g = step.gate;
  const loopPath = step.kind === "action" ? ["onFail"] : ["gate", "onFail"];
  const loop: { goto?: string; maxLoops?: number } = (step.kind === "action" ? step.onFail : g) ?? {};
  const hasLoop = (step.kind === "gate" && g && g.type !== "human") || step.kind === "parallel" || (step.kind === "action" && step.action === "merge-queue.enqueue");

  return (
    <aside aria-label="Step inspector" className="min-w-0 space-y-4">
      <div>
        <p className="text-xs text-muted-fg">{kindWord}{where}</p>
        <h2 className="mono text-[17px] font-semibold [overflow-wrap:anywhere]">{step.id}</h2>
      </div>

      {step.kind === "agent" && (
        <>
          <Field label="Role" htmlFor={`${id}-role`}>
            <select id={`${id}-role`} className={selectClass} value={step.role ?? ""} disabled={dis} onChange={(e) => set(["agent", "role"], e.target.value)}>
              {!roles.includes((step.role ?? "").split("@")[0]!) && <option value={step.role}>{step.role} (no such role)</option>}
              {roles.map((r) => <option key={r} value={r}>{r}</option>)}
            </select>
          </Field>
          <Field label="Harness" htmlFor={`${id}-harness`} hint={`The role's default is ${fallback.harness || defaultHarness}.`}>
            <select id={`${id}-harness`} className={selectClass} value={step.harness ?? ""} disabled={dis} onChange={(e) => set(["agent", "harness"], e.target.value)}>
              <option value="">Role default ({fallback.harness || defaultHarness})</option>
              {harnesses.filter((h) => h.available || h.name === step.harness).map((h) => <option key={h.name} value={h.name}>{h.name}</option>)}
            </select>
          </Field>
          <ModelListbox models={models} harness={harness} value={step.model ?? ""} disabled={dis} label="Model"
            defaultLabel={fallback.model ? `the role's: ${fallback.model}` : "the platform's"} onChange={(ref) => set(["agent", "model"], ref)} />
          <Field label="Budget for this step" htmlFor={`${id}-budget`} hint="Caps what this step may spend; empty takes the role's, then the platform's.">
            <NumberField id={`${id}-budget`} value={step.budget ?? ""} disabled={dis} prefix="$" placeholder="Role default" onCommit={(n) => set(["budgetUSD"], n)} />
          </Field>
          <fieldset className="space-y-1.5">
            <legend className="text-[12.5px] font-medium">Gets from earlier steps</legend>
            <div className="flex flex-wrap gap-x-4 gap-y-1.5">
              {INPUTS.map((i) => (
                <label key={i.value} className="flex items-center gap-1.5 text-xs">
                  <Checkbox checked={inputs.includes(i.value)} disabled={dis} aria-label={i.label}
                    onCheckedChange={(on) => {
                      const next = INPUTS.map((x) => x.value).filter((v) => (v === i.value ? on === true : inputs.includes(v)));
                      set(["inputs"], next.length === INPUTS.length ? undefined : next);
                    }} />
                  {i.label}
                </label>
              ))}
            </div>
          </fieldset>
        </>
      )}

      {step.kind === "gate" && g && (
        <>
          <p className="text-[13px]"><span className="text-muted-fg">Type </span><span className="mono">{g.type}</span>{g.policy && g.policy !== "blocking" ? <span className="text-muted-fg">, {g.policy}</span> : null}</p>
          {g.type === "command" && g.suites && (
            <p className="text-[13px]">
              <span className="text-muted-fg">Suites </span><span className="mono">{g.suites}</span>
              <span className="mt-0.5 block text-xs text-muted-fg">The project's checks from <span className="mono">.factory/config.yaml</span>. Each suite has its own result here and as a <span className="mono">frankie/&lt;suite&gt;</span> status on the commit; one whose paths the change did not touch is skipped.</span>
            </p>
          )}
          {g.type === "command" && !g.suites && (
            <Field label="Commands" htmlFor={`${id}-run`} hint="One per line. Each runs in a fresh pod from the pushed commit.">
              <CommandsField id={`${id}-run`} run={g.run} disabled={dis} onCommit={(run) => set(["gate", "run"], run.length > 0 ? run : undefined)} />
            </Field>
          )}
          {g.step && <p className="text-[13px]"><span className="text-muted-fg">Keeps the work of </span><span className="mono">{g.step}</span></p>}
          {g.type === "human" && <p className="text-xs text-muted-fg">A person decides in the approvals inbox.</p>}
        </>
      )}

      {step.kind === "action" && <p className="text-[13px]"><span className="text-muted-fg">Action </span><span className="mono">{step.action}</span></p>}
      {step.when && <p className="text-xs text-muted-fg">Runs only {step.when.replace(/^when /, "when ")}.</p>}

      {step.kind === "parallel" && (
        <>
          <div className="space-y-1.5">
            <p className="text-[12.5px] font-medium">Branches</p>
            <ul className="flex flex-wrap gap-1.5 text-xs">{step.branches?.map((b) => <li key={b.id} className="mono rounded-full border border-line px-2.5 py-0.5">{b.id}</li>)}</ul>
            {writable && <Button type="button" variant="outline" size="sm" onClick={() => onAddBranch(step)}>Add a reviewer</Button>}
          </div>
          {g && (
            <Field label="Verdicts count when" htmlFor={`${id}-require`}>
              <select id={`${id}-require`} className={selectClass} value={g.require ?? "all"} disabled={dis} onChange={(e) => set(["gate", "require"], e.target.value)}>
                <option value="all">all reviewers approve</option>
                <option value="any">any one reviewer approves</option>
                <option value="majority">a majority approves</option>
              </select>
            </Field>
          )}
        </>
      )}

      {hasLoop && (
        <div className="space-y-1.5">
          <label htmlFor={`${id}-goto`} className="block text-[12.5px] font-medium">When it fails</label>
          <div className="flex gap-2">
            <select id={`${id}-goto`} className={selectClass} value={loop.goto ?? ""} disabled={dis}
              onChange={(e) => {
                const to = e.target.value;
                let next = setStepIn(text, step.at, [...loopPath, "goto"], to);
                // A loop back is `{goto, maxLoops}`; an `action` beside it would contradict it.
                if (to) next = setStepIn(next, step.at, [...loopPath, "action"], undefined);
                next = setStepIn(next, step.at, [...loopPath, "maxLoops"], to ? loop.maxLoops || 2 : undefined);
                onText(next);
              }}>
              <option value="">{step.kind === "action" ? "Fail the run" : "Ask a person"}</option>
              {earlier.map((e) => <option key={e} value={e}>Go back to {e}</option>)}
              {loop.goto && !earlier.includes(loop.goto) && <option value={loop.goto}>Go back to {loop.goto}</option>}
            </select>
            {loop.goto && (
              <Stepper aria-label="Loops at most" className="w-36 shrink-0" min={1} max={10} value={String(loop.maxLoops ?? "")} disabled={dis} less="Fewer loops" more="More loops"
                onChange={(v) => set([...loopPath, "maxLoops"], v === "" ? undefined : Number(v))} />
            )}
          </div>
          {loop.goto && <p className="text-xs text-muted-fg">Goes back at most this many times, then asks a person.</p>}
        </div>
      )}

      {writable && (
        <div className="space-y-1.5 border-t border-line pt-4">
          <Button type="button" variant="outline" className="w-full text-bad" disabled={removeBlock !== undefined} onClick={onRemove}>
            <Trash2Icon className="size-3.5" aria-hidden />{step.kind === "parallel" ? "Remove group" : "Remove step"}
          </Button>
          {removeBlock && <p className="text-xs text-muted-fg">{removeBlock}</p>}
        </div>
      )}
    </aside>
  );
}
