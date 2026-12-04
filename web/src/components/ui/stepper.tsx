import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

const side = "grid w-[38px] shrink-0 cursor-pointer place-items-center border border-edge bg-primary-soft text-base font-semibold text-primary mono hover:enabled:bg-primary hover:enabled:text-primary-fg disabled:cursor-not-allowed disabled:bg-transparent disabled:text-muted-fg pointer-coarse:w-11";

// Stepper is a number field between a minus and a plus button (D225), which
// stop at its bounds. value is what the field holds as typed, so a person can
// clear it and type; onChange gets that text.
export function Stepper({ value, min, max, step = 1, onChange, disabled, className, less = "Less", more = "More", ...props }:
  Omit<ComponentProps<"input">, "value" | "onChange" | "min" | "max" | "step"> & {
    value: string; min: number; max: number; step?: number; onChange: (v: string) => void; less?: string; more?: string;
  }) {
  const n = Number(value);
  const known = value.trim() !== "" && Number.isFinite(n);
  const clamp = (v: number) => String(Math.min(max, Math.max(min, Math.round(v / step) * step)));
  return (
    <div className={cn("flex h-9 max-w-[180px] pointer-coarse:h-11", className)}>
      <button type="button" className={cn(side, "border-r-0")} aria-label={less} disabled={disabled || (known && n <= min)}
        onClick={() => onChange(clamp(known ? n - step : min))}>−</button>
      <input
        type="number"
        inputMode="numeric"
        min={min}
        max={max}
        step={step}
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value)}
        className="mono h-full w-full min-w-14 border border-edge bg-card px-1 text-center text-[13px] font-semibold [appearance:textfield] disabled:cursor-not-allowed disabled:opacity-50 pointer-coarse:text-base [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
        {...props}
      />
      <button type="button" className={cn(side, "border-l-0")} aria-label={more} disabled={disabled || (known && n >= max)}
        onClick={() => onChange(clamp(known ? n + step : min))}>+</button>
    </div>
  );
}
