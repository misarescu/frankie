import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

// Divider is the breathing tick rail (D223) that separates parts of a panel.
export function Divider({ className, ...props }: ComponentProps<"div">) {
  return <div role="separator" data-slot="divider" className={cn("divider my-3.5", className)} {...props} />;
}
