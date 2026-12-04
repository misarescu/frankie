import { cva, type VariantProps } from "class-variance-authority";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

// Blueprint badges (D223): square, mono uppercase, with a 3px bar on the left
// in the badge's colour.
export const badgeVariants = cva(
  "mono inline-flex items-center gap-1.5 border-l-[3px] border-current py-0.5 pr-2 pl-1.5 text-[11px] leading-4 font-semibold tracking-[0.03em] whitespace-nowrap uppercase [&_svg]:shrink-0",
  {
    variants: {
      tone: {
        neutral: "bg-muted text-muted-fg",
        outline: "border-l-edge bg-transparent text-muted-fg",
        primary: "bg-primary-soft text-primary",
        warn: "bg-warn-soft text-warn",
        ok: "bg-ok-soft text-ok",
        bad: "bg-bad-soft text-bad",
        solid: "border-l-warn bg-warn text-bg",
      },
    },
    defaultVariants: { tone: "neutral" },
  },
);

export type BadgeTone = NonNullable<VariantProps<typeof badgeVariants>["tone"]>;

export function Badge({ className, tone, ...props }: ComponentProps<"span"> & VariantProps<typeof badgeVariants>) {
  return <span data-slot="badge" className={cn(badgeVariants({ tone }), className)} {...props} />;
}
