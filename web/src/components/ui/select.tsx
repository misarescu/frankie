import type { ComponentProps } from "react";
import { fieldClass } from "@/components/ui/field";
import { cn } from "@/lib/utils";

// Select is a native select dressed as the theme's fields.
export function Select({ className, ...props }: ComponentProps<"select">) {
  return <select data-slot="select" className={cn(fieldClass, "h-9 pointer-coarse:min-h-11", className)} {...props} />;
}
