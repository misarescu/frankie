import { BookOpenIcon, BugIcon, CircleDotIcon, LayersIcon, SquareCheckIcon } from "lucide-react";
import { cn } from "@/lib/utils";

const types = {
  epic: { icon: LayersIcon, color: "text-primary" },
  story: { icon: BookOpenIcon, color: "text-ok" },
  task: { icon: SquareCheckIcon, color: "text-muted-fg" },
  issue: { icon: CircleDotIcon, color: "text-muted-fg" },
  bug: { icon: BugIcon, color: "text-bad" },
};

// TypeIcon marks an issue's type: a bug, or the label its tracker gave it: epic,
// story, task, or none (D214).
export function TypeIcon({ type, className }: { type: string; className?: string }) {
  const t = types[type as keyof typeof types] ?? types.issue;
  return (
    <span className={cn("inline-flex shrink-0", t.color)} title={type}>
      <t.icon className={cn("size-3.5", className)} aria-label={type} />
    </span>
  );
}

const tagColor: Record<string, string> = { epic: "text-accent", story: "text-primary" };

// TypeTag is the list's type mark (the mock's .tt): an outlined mono tag, the
// epic in the accent colour, the story in the primary, the rest muted.
export function TypeTag({ type }: { type: string }) {
  return (
    <span className={cn("mono shrink-0 px-[5px] py-px text-[11px] leading-4 font-semibold tracking-[0.04em] uppercase outline-1 -outline-offset-1 outline-current", tagColor[type] ?? "text-muted-fg")}>
      {type}
    </span>
  );
}
