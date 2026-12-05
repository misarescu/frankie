import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

// Stats is a page's summary strip (the mock's .stats): four figures in one
// outlined row, two by two at phone width, with a rule between them.
export function Stats({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div
      data-slot="stats"
      className={cn(
        "grid grid-cols-2 bg-card outline-1 -outline-offset-1 outline-line sm:grid-cols-4",
        "[&>*]:border-l [&>*]:border-line [&>*:first-child]:border-l-0 max-sm:[&>*:nth-child(3)]:border-l-0 max-sm:[&>*:nth-child(n+3)]:border-t",
        className,
      )}
    >
      {children}
    </div>
  );
}

// Stat is one figure of the strip: a mono label, the figure in the display face, a line under it.
export function Stat({ label, value, sub, tone }: { label: string; value: ReactNode; sub?: ReactNode; tone?: "warn" | "primary" | "bad" | "ok" }) {
  return (
    <div className="grid min-w-0 gap-0.5 px-3.5 py-2.5">
      <div data-slot="stat-label" className="field-label">{label}</div>
      <div data-slot="stat-value" className={cn("display tnum text-[22px] leading-[1.1]", tone && { warn: "text-warn", primary: "text-primary", bad: "text-bad", ok: "text-ok" }[tone])}>{value}</div>
      {sub && <div className="text-[12.5px] text-muted-fg [overflow-wrap:anywhere]">{sub}</div>}
    </div>
  );
}
