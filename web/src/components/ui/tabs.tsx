import { Tabs as TabsPrimitive } from "radix-ui";
import type { ComponentProps } from "react";
import { cn } from "@/lib/utils";

export function Tabs({ className, ...props }: ComponentProps<typeof TabsPrimitive.Root>) {
  return <TabsPrimitive.Root data-slot="tabs" className={cn("flex flex-col gap-4", className)} {...props} />;
}

export function TabsList({ className, ...props }: ComponentProps<typeof TabsPrimitive.List>) {
  return <TabsPrimitive.List data-slot="tabs-list" className={cn("scroll-thin flex gap-1 overflow-x-auto overflow-y-hidden border-b border-edge", className)} {...props} />;
}

export function TabsTrigger({ className, ...props }: ComponentProps<typeof TabsPrimitive.Trigger>) {
  return (
    <TabsPrimitive.Trigger
      data-slot="tabs-trigger"
      className={cn(
        "mono flex min-h-[34px] shrink-0 cursor-pointer items-center gap-1.5 px-3 py-1.5 text-[11.5px] font-semibold tracking-[0.05em] text-fg uppercase shadow-[inset_0_-3px_0_transparent] transition-colors hover:text-primary data-[state=active]:text-primary data-[state=active]:shadow-[inset_0_-3px_0_var(--primary)] pointer-coarse:min-h-11",
        className,
      )}
      {...props}
    />
  );
}

export function TabsContent({ className, ...props }: ComponentProps<typeof TabsPrimitive.Content>) {
  return <TabsPrimitive.Content data-slot="tabs-content" className={cn("min-w-0 rounded-sm", className)} {...props} />;
}

// TabCount is the count a tab shows beside its label.
export function TabCount({ className, ...props }: ComponentProps<"span">) {
  return <span className={cn("tnum mono px-1 text-[11px] font-medium text-muted-fg", className)} {...props} />;
}
