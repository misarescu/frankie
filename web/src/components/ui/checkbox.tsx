import { Checkbox as CheckboxPrimitive } from "radix-ui";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

// Checkbox is the mock's square box (D225): a 24px frame in the edge colour
// that fills with the primary and shows a diamond when checked, a bar when
// some are (indeterminate). On a touch screen the box keeps its size inside a
// 44px target (its padding, outside the painted content box).
export function Checkbox({ className, ...props }: ComponentProps<typeof CheckboxPrimitive.Root>) {
  return (
    <CheckboxPrimitive.Root
      data-slot="checkbox"
      className={cn(
        "peer group grid size-6 shrink-0 cursor-pointer place-items-center bg-transparent bg-clip-content outline-1 -outline-offset-1 outline-edge hover:outline-primary",
        "disabled:cursor-not-allowed disabled:outline-dashed data-[state=checked]:bg-primary data-[state=checked]:outline-primary data-[state=indeterminate]:bg-primary data-[state=indeterminate]:outline-primary",
        "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
        "pointer-coarse:size-11 pointer-coarse:p-2.5 pointer-coarse:-outline-offset-[11px] pointer-coarse:focus-visible:-outline-offset-[9px]",
        className,
      )}
      {...props}
    >
      <CheckboxPrimitive.Indicator data-slot="checkbox-indicator" className="grid place-items-center">
        <span className="block size-[9px] rotate-45 bg-primary-fg group-data-[state=indeterminate]:h-0.5 group-data-[state=indeterminate]:w-[11px] group-data-[state=indeterminate]:rotate-0" />
      </CheckboxPrimitive.Indicator>
    </CheckboxPrimitive.Root>
  );
}
