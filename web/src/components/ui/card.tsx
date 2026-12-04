import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

// Card is a Blueprint plate (D223): square, its edge drawn as an inset
// outline so rows inside never cover it, with corner brackets on top.
export function Card({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="card" className={cn("plate min-w-0 bg-card outline -outline-offset-1 outline-line", className)} {...props} />;
}

export function CardHeader({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="card-header" className={cn("flex items-center justify-between gap-3 border-b border-line px-4 py-2.5", className)} {...props} />;
}

export function CardTitle({ className, ...props }: ComponentProps<"h3">) {
  return <h3 data-slot="card-title" className={cn("display text-[14px] leading-5", className)} {...props} />;
}

export function CardDescription({ className, ...props }: ComponentProps<"p">) {
  return <p data-slot="card-description" className={cn("text-xs text-muted-fg", className)} {...props} />;
}

export function CardContent({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="card-content" className={cn("px-4 py-3", className)} {...props} />;
}

export function CardFooter({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="card-footer" className={cn("border-t border-line bg-muted px-4 py-3", className)} {...props} />;
}
