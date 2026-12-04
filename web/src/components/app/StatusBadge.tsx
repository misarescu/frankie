import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import { statusLabel, statusTone } from "@/status";

// StatusBadge is a status chip in the theme's tones and words. Only a status
// that waits for a person carries a dot, and it blinks with the heartbeat (D223).
export function StatusBadge({ status, label, className }: { status: string; label?: string; className?: string }) {
  return (
    <Badge tone={statusTone(status)} className={cn(status === "canceled" && "line-through", className)}>
      {status === "awaiting_human" && <span aria-hidden="true" className="heartbeat size-[7px] shrink-0 rounded-full bg-current shadow-[0_0_6px_currentColor]" />}
      {label ?? statusLabel(status)}
    </Badge>
  );
}
