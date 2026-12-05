import type { ComponentProps, CSSProperties } from "react";
import { cn } from "@/lib/utils";
import type { RailState } from "@/status";

// Rail is a progress rail (D223), in place of a progress bar: a tick track
// with a fill and a diamond head. Current flows through a running fill, a
// finished one is green and breathes, a failed one is red, and one that has
// not moved has an idle head. The head itself never blinks.
export function Rail({ value, state, label, className, ...props }: Omit<ComponentProps<"div">, "children"> & { value: number; state: RailState; label: string }) {
  const pct = Math.max(0, Math.min(100, Math.round(value)));
  return (
    <div
      data-slot="rail"
      data-state={state}
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={pct}
      className={cn("rail w-full min-w-0", className)}
      style={{ "--d": `${pct}%` } as CSSProperties}
      {...props}
    >
      <div className="rail-track ticks" />
      <div className="rail-glow" />
      <div className="rail-fill">
        {state === "running" && (
          <>
            <div className="rail-cur" />
            <div className="rail-cur2" />
          </>
        )}
      </div>
      <div className="rail-head" />
    </div>
  );
}
