import { cva, type VariantProps } from "class-variance-authority";
import { Slot } from "radix-ui";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

// Blueprint buttons (D223): the framed variants at text sizes read as
// [ LABEL ], in mono uppercase; icon, inline, ghost and link buttons stay bare.
// On a touch screen every button is at least 44px tall.
export const buttonVariants = cva(
  "inline-flex shrink-0 cursor-pointer items-center font-medium whitespace-nowrap transition-colors disabled:pointer-events-none disabled:opacity-50 [&_svg]:shrink-0",
  {
    variants: {
      variant: {
        default: "bg-primary text-primary-fg hover:opacity-90",
        accent: "bg-accent text-accent-fg hover:opacity-90",
        outline: "border border-dashed border-edge bg-transparent hover:bg-hover",
        ghost: "hover:bg-hover",
        destructive: "border border-bad bg-transparent text-bad hover:bg-bad-soft",
        soft: "bg-primary-soft text-primary hover:opacity-90",
        link: "text-primary underline-offset-4 hover:underline",
      },
      size: {
        sm: "h-7 gap-1.5 px-2.5 text-xs pointer-coarse:min-h-11",
        md: "h-8 gap-2 px-3 text-[13px] pointer-coarse:min-h-11",
        icon: "size-8 justify-center pointer-coarse:size-11",
        "icon-sm": "size-7 justify-center pointer-coarse:size-11",
        inline: "h-auto gap-1 p-0 text-[13px]",
      },
    },
    compoundVariants: [
      {
        variant: ["default", "accent", "outline", "destructive", "soft"],
        size: ["sm", "md"],
        className: "bracketed mono justify-center font-semibold tracking-[0.05em] uppercase",
      },
      { variant: ["default", "accent", "outline", "destructive", "soft"], size: "sm", className: "text-[11px]" },
      { variant: ["default", "accent", "outline", "destructive", "soft"], size: "md", className: "text-[11.5px]" },
    ],
    defaultVariants: { variant: "default", size: "md" },
  },
);

export type ButtonProps = ComponentProps<"button"> & VariantProps<typeof buttonVariants> & { asChild?: boolean };

export function Button({ className, variant, size, asChild = false, type, ...props }: ButtonProps) {
  const Comp = asChild ? Slot.Root : "button";
  return <Comp data-slot="button" type={asChild ? undefined : (type ?? "button")} className={cn(buttonVariants({ variant, size }), className)} {...props} />;
}
