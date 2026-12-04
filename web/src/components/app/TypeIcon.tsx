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
