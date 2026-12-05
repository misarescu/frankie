import type { ComponentProps } from "react";
import { fieldClass } from "@/components/ui/field";
import { cn } from "@/lib/utils";

export function Textarea({ className, ...props }: ComponentProps<"textarea">) {
  return <textarea data-slot="textarea" className={cn(fieldClass, "min-h-16 py-[7px] leading-relaxed", className)} {...props} />;
}
