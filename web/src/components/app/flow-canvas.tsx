import { type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import type { Outline, StepOutline } from "@/workflow-yaml";

// What a node says under its name (the mock's .meta): its kind and who or what
// runs it, in plain mono-free text, then where a failure goes.
function meta(s: StepOutline, labels: (s: StepOutline) => string): string {
  const g = s.gate;
  if (s.kind === "agent") return ["agent", labels(s)].filter(Boolean).join(" · ");
  if (s.kind === "action") return ["action", s.action].filter(Boolean).join(" · ");
  if (s.kind === "gate" && g) {
    return ["gate", g.type === "command" ? g.run.join(", ") || "command" : g.type === "human" ? "a person decides" : g.type === "benchmark" ? "benchmark, keeps a measured gain" : g.step ? `${g.type}, keeps ${g.step}` : g.type].join(" · ");
  }
  if (s.kind === "parallel") return ["in parallel", g?.require ? (g.require === "all" ? "all must approve" : g.require === "any" ? "any one may approve" : "a majority approves") : ""].filter(Boolean).join(" · ");
  return s.kind;
}

function Detail({ s, labels }: { s: StepOutline; labels: (s: StepOutline) => string }) {
  const g = s.gate;
  const loop = g?.goto ? { to: g.goto, max: g.maxLoops } : s.onFail?.goto ? { to: s.onFail.goto, max: s.onFail.maxLoops } : undefined;
  return (
    <span className="flex flex-col gap-0.5 text-[12.5px] text-muted-fg">
      <span className="[overflow-wrap:anywhere]">{meta(s, labels)}</span>
      {s.when && <span>{s.when}</span>}
      {loop && <span className="text-warn">fails back to {loop.to}{loop.max ? `, up to ${loop.max} ${loop.max === 1 ? "time" : "times"}` : ""}</span>}
    </span>
  );
}

// FlowCanvas draws a definition as the mock's flow: a vertical line with a
// diamond per step, primary for what an agent or an action does and gold for a
// gate, each step a card, a parallel group's branches nested in the same style.
// It is drawn from the text of the definition, so it follows every edit at once.
export function FlowCanvas({ outline, selected, onSelect, labels, onAddStep, onAddBranch, writable }: {
  outline: Outline;
  selected: string | undefined;
  onSelect: (id: string) => void;
  // Who runs an agent step, as a person reads it: "coder · claude-code · Sonnet 5.5".
  labels: (s: StepOutline) => string;
  onAddStep: () => void;
  onAddBranch: (group: StepOutline) => void;
  writable: boolean;
}) {
  // A reviewer joins the parallel group of the selected step, else the first group.
  const groups = outline.steps.filter((s) => s.kind === "parallel");
  const group = groups.find((g) => g.id === selected || g.branches?.some((b) => b.id === selected)) ?? groups[0];
  const diamond = (gold: boolean) => <span aria-hidden className={cn("absolute top-3.5 -left-[21px] size-2.5 rotate-45", gold ? "bg-gold" : "bg-primary")} />;
  const card = (s: StepOutline, children?: ReactNode) => (
    <button type="button" aria-pressed={selected === s.id} aria-label={`${s.kind} step ${s.id}`} onClick={() => onSelect(s.id)}
      className={cn("flex w-full cursor-pointer flex-col items-start gap-1 bg-card px-2.5 py-2.5 text-left text-[13px] outline -outline-offset-1 outline-line hover:bg-muted/60 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring",
        selected === s.id && "outline-2 -outline-offset-2 outline-primary")}>
      <span className="font-semibold [overflow-wrap:anywhere]">{s.id}</span>
      {children ?? <Detail s={s} labels={labels} />}
    </button>
  );
  return (
    <div className="min-w-0 space-y-2.5">
      <ol aria-label={`Steps of ${outline.name}`} className="my-1 ml-1.5 grid min-w-0 gap-0 border-l-2 border-edge pl-3.5">
        {outline.steps.map((s, i) => (
          <li key={`${s.id}-${i}`} className="relative my-1.5 min-w-0">
            {diamond(s.kind === "gate" || s.kind === "parallel")}
            {s.kind === "parallel" ? (
              <div role="group" aria-label={`${s.id}, in parallel`} className="space-y-1.5 bg-card p-2 outline -outline-offset-1 outline-line">
                {card(s, <Detail s={{ ...s, kind: "parallel" }} labels={labels} />)}
                <ul className="ml-3 grid gap-1.5 border-l border-edge pl-2.5">
                  {s.branches?.map((b) => <li key={b.id} className="min-w-0">{card(b)}</li>)}
                </ul>
              </div>
            ) : card(s)}
          </li>
        ))}
      </ol>
      {writable && (
        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="outline" onClick={onAddStep}>Add a step</Button>
          {group && <Button type="button" variant="outline" onClick={() => onAddBranch(group)}>Add a reviewer</Button>}
        </div>
      )}
    </div>
  );
}
