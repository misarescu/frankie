import { cn } from "@/lib/utils";

// RunningMark marks the step that is running (D223): an outlined diamond with
// a gold core that turns a quarter, then rests. Its row carries step-scan.
export function RunningMark({ className }: { className?: string }) {
  return (
    <span aria-hidden="true" className={cn("grid size-4 shrink-0 place-items-center", className)}>
      <i className="step-mark" />
    </span>
  );
}
