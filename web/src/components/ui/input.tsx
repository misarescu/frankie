import type { ComponentProps } from "react";
import { fieldClass } from "@/components/ui/field";
import { cn } from "@/lib/utils";

export function Input({ className, type, ...props }: ComponentProps<"input">) {
  return <input type={type} data-slot="input" className={cn(fieldClass, "h-9 pointer-coarse:min-h-11", className)} {...props} />;
}
