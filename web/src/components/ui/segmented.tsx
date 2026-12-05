import { ToggleGroup } from "radix-ui";
import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

export type SegmentedOption<T extends string> = { value: T; label: ReactNode };

// Segmented picks one of a few views or filters (the mock's .sg): its label in
// small mono capitals, then joined mono buttons, the chosen one filled.
export function Segmented<T extends string>({ options, value, onValueChange, className, label }: {
  options: SegmentedOption<T>[];
  value: T;
  onValueChange: (v: T) => void;
  className?: string;
  label: string;
}) {
  return (
    <div className={cn("inline-flex max-w-full min-w-0 items-center", className)}>
      <span aria-hidden="true" data-slot="segmented-label" className="field-label mr-2 shrink-0">{label}</span>
      <ToggleGroup.Root
        type="single"
        value={value}
        aria-label={label}
        onValueChange={(v) => { if (v) onValueChange(v as T); }}
        className="scroll-thin inline-flex min-w-0 overflow-x-auto"
      >
        {options.map((o) => (
          <ToggleGroup.Item
            key={o.value}
            value={o.value}
            className={cn(
              "mono flex min-h-[34px] shrink-0 cursor-pointer items-center gap-1.5 border border-edge bg-card px-3 py-1.5 text-[11.5px] font-semibold tracking-[0.05em] whitespace-nowrap text-fg uppercase pointer-coarse:min-h-11 [&+&]:border-l-0",
              "data-[state=on]:border-primary data-[state=on]:bg-primary data-[state=on]:text-primary-fg",
            )}
          >
            {o.label}
          </ToggleGroup.Item>
        ))}
      </ToggleGroup.Root>
    </div>
  );
}
