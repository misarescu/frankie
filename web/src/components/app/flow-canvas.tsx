import { PlusIcon, UndoIcon, UserCheckIcon } from "lucide-react";
import type { ReactNode } from "react";
import { cn } from "@/lib/utils";
import type { Outline, StepOutline } from "@/workflow-yaml";

const pill = {
  agent: "bg-primary-soft text-primary",
  gate: "bg-warn-soft text-warn",
  action: "bg-muted text-muted-fg",
  parallel: "bg-muted text-muted-fg",
} as const;

function Pill({ kind }: { kind: StepOutline["kind"] }) {
  return <span className={cn("rounded-full px-2 py-px text-xs2", pill[kind])}>{kind}</span>;
}

function Link() {
  return <div aria-hidden className="h-6 w-0.5 shrink-0 bg-line" />;
}

// What a node says under its name: who runs it, what it runs, where a failure goes.
function Detail({ s, labels }: { s: StepOutline; labels: (s: StepOutline) => string }) {
  const g = s.gate;
  const loop = g?.goto ? { to: g.goto, max: g.maxLoops } : s.onFail?.goto ? { to: s.onFail.goto, max: s.onFail.maxLoops } : undefined;
  return (
    <>
      {s.kind === "agent" && <span className="text-xs text-muted-fg [overflow-wrap:anywhere]">{labels(s)}</span>}
      {s.kind === "action" && <span className="text-xs text-muted-fg">{s.action}</span>}
      {s.kind === "gate" && g && (
        <span className="text-xs text-muted-fg [overflow-wrap:anywhere]">{g.type === "command" ? g.run.join(", ") || "command" : g.type === "human" ? "a person decides" : g.step ? `${g.type}, keeps ${g.step}` : g.type}</span>
      )}
      {s.when && <span className="text-xs text-muted-fg">{s.when}</span>}
      {loop && (
        <span className="flex items-center gap-1 text-xs text-warn">
          <UndoIcon className="size-3 shrink-0" aria-hidden />fails back to {loop.to}{loop.max ? `, up to ${loop.max} ${loop.max === 1 ? "time" : "times"}` : ""}
        </span>
      )}
    </>
  );
}

// FlowCanvas draws a definition as a flow: the steps top to bottom, a parallel
// group's branches side by side, and under a gate where a failure goes back to.
// A step is a button that selects it; the inspector next to it edits it. It is
// drawn from the text of the definition, so it follows every edit at once.
export function FlowCanvas({ outline, selected, onSelect, labels, onAddStep, onAddBranch, writable }: {
  outline: Outline;
  selected: string | undefined;
  onSelect: (id: string) => void;
  // Who runs an agent step, as a person reads it: "coder · Claude Code · Sonnet 5.5".
  labels: (s: StepOutline) => string;
  onAddStep: () => void;
  onAddBranch: (group: StepOutline) => void;
  writable: boolean;
}) {
  const card = (s: StepOutline, children?: ReactNode, wide = false) => (
    <button type="button" aria-pressed={selected === s.id} aria-label={`${s.kind} step ${s.id}`} onClick={() => onSelect(s.id)}
      className={cn("flex cursor-pointer flex-col items-start gap-1 rounded-[10px] border bg-card px-3.5 py-3 text-left text-[13px] shadow-xs hover:bg-muted/60",
        wide ? "w-72 max-w-full" : "w-full sm:w-52", selected === s.id ? "border-2 border-primary ring-4 ring-primary-soft" : "border-line")}>
      <span className="flex items-center gap-2">
        <Pill kind={s.kind} />
        <span className="mono text-[13px] font-medium [overflow-wrap:anywhere]">{s.id}</span>
        {s.gate?.type === "human" && <UserCheckIcon className="size-3.5 text-warn" aria-label="a person decides" />}
      </span>
      {children ?? <Detail s={s} labels={labels} />}
    </button>
  );
  return (
    <div className="flex min-w-0 flex-col items-center py-2">
      <ol aria-label={`Steps of ${outline.name}`} className="flex w-full min-w-0 flex-col items-center">
        {outline.steps.map((s, i) => (
          <li key={`${s.id}-${i}`} className="flex w-full min-w-0 flex-col items-center">
            {i > 0 && <Link />}
            {s.kind === "parallel" ? (
              <div className="flex max-w-full flex-col items-center gap-2.5 rounded-xl border border-dashed border-muted-fg/40 p-3" role="group" aria-label={`${s.id}, in parallel`}>
                <button type="button" aria-pressed={selected === s.id} onClick={() => onSelect(s.id)}
                  className={cn("cursor-pointer rounded-md px-2 py-0.5 text-xs text-muted-fg hover:bg-muted", selected === s.id && "bg-primary-soft text-fg ring-2 ring-primary")}>
                  <span className="mono text-fg">{s.id}</span> runs in parallel{s.gate?.require ? `, ${s.gate.require === "all" ? "all must approve" : s.gate.require === "any" ? "any one may approve" : "a majority approves"}` : ""}
                </button>
                <ul className="flex w-full flex-wrap justify-center gap-2.5">
                  {s.branches?.map((b) => <li key={b.id} className="w-full sm:w-auto">{card(b)}</li>)}
                  {writable && (
                    <li className="w-full sm:w-auto">
                      <button type="button" aria-label="Add a reviewer" title="Add a reviewer" onClick={() => onAddBranch(s)}
                        className="flex h-full min-h-14 w-full cursor-pointer items-center justify-center gap-1.5 rounded-[10px] border border-dashed border-muted-fg/40 bg-card px-3 text-xs text-muted-fg hover:bg-muted sm:w-11 sm:px-0">
                        <PlusIcon className="size-3.5" aria-hidden /><span className="sm:hidden">Add a reviewer</span>
                      </button>
                    </li>
                  )}
                </ul>
                {s.gate && <Detail s={{ ...s, kind: "gate" }} labels={labels} />}
              </div>
            ) : card(s, undefined, true)}
          </li>
        ))}
      </ol>
      {writable && (
        <>
          <Link />
          <button type="button" onClick={onAddStep}
            className="flex h-8.5 cursor-pointer items-center gap-1.5 rounded-lg border border-dashed border-muted-fg/40 bg-card px-3.5 text-[12.5px] text-muted-fg hover:bg-muted hover:text-fg">
            <PlusIcon className="size-3" aria-hidden />Add a step
          </button>
        </>
      )}
    </div>
  );
}
