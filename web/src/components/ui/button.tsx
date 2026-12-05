import { cva, type VariantProps } from "class-variance-authority";
import { Slot } from "radix-ui";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

// Blueprint buttons (D223, the mock's .b): the framed variants at text sizes
// read as [ LABEL ], in mono uppercase and text only. A framed button that is
// enabled has a solid edge; only a disabled one is an empty dashed frame.
// Icon, inline, ghost and link buttons stay bare. On a touch screen every
// button is at least 44px tall.
const ring = "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-solid focus-visible:outline-ring";

export const buttonVariants = cva(
  "inline-flex shrink-0 cursor-pointer items-center font-medium whitespace-nowrap transition-colors disabled:cursor-not-allowed [&_svg]:shrink-0",
  {
    variants: {
      variant: {
        default: "bg-primary text-primary-fg hover:not-disabled:opacity-90",
        accent: "bg-accent text-accent-fg hover:not-disabled:opacity-90",
        outline: cn("bg-transparent text-fg outline-1 -outline-offset-1 outline-edge hover:not-disabled:text-primary hover:not-disabled:outline-primary", ring),
        ghost: "hover:bg-hover disabled:opacity-50",
        destructive: cn("bg-transparent text-bad outline-1 -outline-offset-1 outline-bad hover:not-disabled:bg-bad-soft", ring),
        soft: "bg-primary-soft text-primary hover:not-disabled:opacity-90",
        link: "text-primary underline-offset-4 hover:underline disabled:opacity-50",
      },
      size: {
        sm: "h-7 gap-1.5 px-[9px] pointer-coarse:min-h-11",
        md: "h-[34px] gap-2 px-3 pointer-coarse:min-h-11",
        icon: "size-8 justify-center pointer-coarse:size-11 disabled:opacity-50",
        "icon-sm": "size-7 justify-center pointer-coarse:size-11 disabled:opacity-50",
        inline: "h-auto gap-1 p-0 text-[13px] disabled:opacity-50",
      },
    },
    compoundVariants: [
      {
        variant: ["default", "accent", "outline", "destructive", "soft"],
        size: ["sm", "md"],
        className: cn(
          "bracketed mono justify-center gap-0 font-semibold tracking-[0.05em] uppercase [&_svg]:hidden",
          "disabled:bg-transparent disabled:text-muted-fg disabled:outline-1 disabled:outline-dashed disabled:-outline-offset-1 disabled:outline-edge",
        ),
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
