import { RotateCcwIcon, Trash2Icon, UndoIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import type { Removal } from "@/workflow-files";

// RemovalControl is the way to remove a workflow or a role, or to put back the
// built-in one, with the reason when it cannot be done: a role a workflow still
// runs, a workflow the project still names, the platform's own definition. The
// control plane refuses the same changes when saved; this says why at once.
export function RemovalControl({ removal, removed, what, onApply, onUndo, disabled }: {
  removal: Removal;
  // Its removal is already in the change.
  removed: boolean;
  what: "workflow" | "role";
  onApply: () => void;
  onUndo: () => void;
  disabled: boolean;
}) {
  if (removed) {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs" role="status">
        <span className="text-bad">Removed in your change.</span>
        <Button variant="outline" size="sm" disabled={disabled} onClick={onUndo}><UndoIcon className="size-3" aria-hidden />Undo the removal</Button>
      </div>
    );
  }
  const label = removal.kind === "reset" ? "Reset to built-in" : removal.kind === "discard" ? `Discard this ${what}` : `Remove ${what}`;
  const Icon = removal.kind === "reset" ? RotateCcwIcon : Trash2Icon;
  const can = removal.kind !== "none" && removal.kind !== "blocked";
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs">
      <Button variant="outline" size="sm" className={can ? "text-bad" : undefined} disabled={disabled || !can} onClick={onApply} aria-describedby={can ? undefined : "removal-reason"}>
        <Icon className="size-3" aria-hidden />{label}
      </Button>
      {removal.kind === "none" || removal.kind === "blocked"
        ? <span id="removal-reason" className="text-muted-fg [overflow-wrap:anywhere]">{removal.reason}</span>
        : <span className="text-muted-fg">{removal.note}</span>}
    </div>
  );
}
