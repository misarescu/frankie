import { Fragment } from "react";
import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import { statusTone } from "@/status";
import type { StageStatus } from "@/releases";

// Pipeline is a release's stages in order (the mock's .pipe): a badge each, in
// the tone of its state, joined by arrows. details adds words after a stage's
// name ("verified 13:40", "waiting for you"). checking: the gates are still
// loading, so a stage that waits for a person may be missing.
export function Pipeline({ stages, details, checking = false, className }: {
  stages: StageStatus[]; details?: Record<string, string>; checking?: boolean; className?: string;
}) {
  const hint = checking && <span role="status" className="text-xs text-muted-fg">checking for a gate</span>;
  if (stages.length === 0) return hint || <span className={cn("text-xs text-muted-fg", className)}>no stage started</span>;
  return (
    <div className={cn("inline-flex min-w-0 flex-wrap items-center gap-1.5 text-muted-fg", className)} aria-label="Stages">
      {stages.map((s, n) => (
        <Fragment key={s.stage}>
          {n > 0 && <span aria-hidden="true">→</span>}
          <Badge tone={statusTone(s.status)} title={`${s.stage}: ${s.status.replaceAll("_", " ")}`}>
            {s.status === "awaiting_human" && <span aria-hidden="true" className="heartbeat size-[7px] shrink-0 rounded-full bg-current shadow-[0_0_6px_currentColor]" />}
            {s.stage}{details?.[s.stage] && <> · {details[s.stage]}</>}
            <span className="sr-only"> {s.status.replaceAll("_", " ")}</span>
          </Badge>
        </Fragment>
      ))}
      {hint}
    </div>
  );
}
