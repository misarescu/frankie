import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

export function Kbd({ className, ...props }: ComponentProps<"kbd">) {
  return <kbd data-slot="kbd" className={cn("mono border border-edge px-1.5 text-xs font-semibold text-fg", className)} {...props} />;
}
