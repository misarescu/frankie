import { BotIcon, GitForkIcon, ShieldCheckIcon, UndoIcon, UserCheckIcon, ZapIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import { graphOf, type GraphNode, type ParsedWorkflow } from "@/workflows";

const icons: Record<GraphNode["kind"], ReactNode> = {
  agent: <BotIcon className="size-3.5" aria-hidden />,
  gate: <ShieldCheckIcon className="size-3.5" aria-hidden />,
  action: <ZapIcon className="size-3.5" aria-hidden />,
  parallel: <GitForkIcon className="size-3.5" aria-hidden />,
};

const kindLabel: Record<GraphNode["kind"], string> = { agent: "agent", gate: "gate", action: "action", parallel: "parallel" };

// WorkflowGraph draws a definition's steps in the order they run: agents, gates
// and actions, a parallel group's branches side by side, and under a gate where
// a failure goes back to (D169). It is drawn from the parsed definition, so it
// follows each edit as soon as the control plane has parsed it.
export function WorkflowGraph({ workflow }: { workflow: ParsedWorkflow }) {
  const nodes = graphOf(workflow);
  return (
    <ol aria-label={`Steps of ${workflow.name}`} className="space-y-0">
      {nodes.map((n, i) => (
        <li key={n.id} className="relative pl-6">
          <span aria-hidden className={cn("absolute top-0 left-[9px] w-px bg-line", i === nodes.length - 1 ? "h-4" : "h-full")} />
          <span aria-hidden className="absolute top-3.5 left-1 size-3 rounded-full border-2 border-line bg-card" />
          <div className="pb-3"><Node node={n} /></div>
        </li>
      ))}
    </ol>
  );
}

function Node({ node: n }: { node: GraphNode }) {
  return (
    <div className="rounded-lg border border-line bg-card px-3 py-2 text-[13px]">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="text-muted-fg">{icons[n.kind]}</span>
        <span className="mono text-[12.5px] font-medium [overflow-wrap:anywhere]">{n.id}</span>
        <Badge tone={n.kind === "gate" ? "warn" : n.kind === "agent" ? "primary" : "neutral"}>{kindLabel[n.kind]}</Badge>
        {n.title !== n.id && <span className="[overflow-wrap:anywhere]">{n.title}</span>}
        {n.title.startsWith("human") && <UserCheckIcon className="size-3.5 text-warn" aria-label="a person decides" />}
      </div>
      {n.detail.length > 0 && (
        <ul className="mt-1 space-y-0.5 text-xs text-muted-fg">
          {n.detail.map((d, i) => <li key={i} className="mono [overflow-wrap:anywhere]">{d}</li>)}
        </ul>
      )}
      {n.when && <p className="mt-1 text-xs text-muted-fg">{n.when}</p>}
      {n.branches && (
        <ul className="mt-2 grid gap-2 sm:grid-cols-2">
          {n.branches.map((b) => <li key={b.id}><Node node={b} /></li>)}
        </ul>
      )}
      {n.gate && <div className="mt-2"><Node node={n.gate} /></div>}
      {n.loop && (
        <p className="mt-1.5 flex items-center gap-1.5 text-xs text-warn">
          <UndoIcon className="size-3" aria-hidden />
          <span>on failure back to <span className="mono">{n.loop.to}</span>, up to {n.loop.max} {n.loop.max === 1 ? "time" : "times"}</span>
        </p>
      )}
    </div>
  );
}
