import type { ComponentProps, ReactNode } from "react";
import { StarMark } from "@/components/app/StarMark";
import { cn } from "@/lib/utils";

// PlateHead is a plate's heading row (the mock's `.plate h2`): the title in the
// display face as an h2, with what belongs on its right (an action or a badge).
export function PlateHead({ title, right, className }: { title: ReactNode; right?: ReactNode; className?: string }) {
  return (
    <div data-slot="card-header" className={cn("flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-[13px] pt-3 pb-2.5 [&+[data-slot=card-content]]:pt-0", className)}>
      <h2 className="display min-w-0 text-[15px] leading-5">{title}</h2>
      {right}
    </div>
  );
}

// Note is the mock's `.note`: one short line of explanation, muted.
export function Note({ className, ...props }: ComponentProps<"p">) {
  return <p className={cn("mt-2 text-[13px] leading-normal text-muted-fg", className)} {...props} />;
}

// SectionHead is the mock's `.sech`: a heading in the display face above a
// table plate or a list.
export function SectionHead({ className, ...props }: ComponentProps<"h2">) {
  return <h2 className={cn("display mt-4 mb-2 text-base leading-tight", className)} {...props} />;
}

// RowList is the mock's `.rlist`: rows with a hairline under each, name first
// and the actions pushed to the right (`ml-auto` on the last child).
export function RowList({ className, ...props }: ComponentProps<"ul">) {
  return <ul className={cn("mb-2.5 grid gap-1.5 [&>li]:flex [&>li]:flex-wrap [&>li]:items-center [&>li]:gap-x-2.5 [&>li]:gap-y-2 [&>li]:border-b [&>li]:border-line [&>li]:py-1.5", className)} {...props} />;
}

// Brand is the mark and the name at the top of a sign-in card (the mock's `.brand`).
export function Brand() {
  return (
    <div className="mb-3 flex items-center gap-2">
      <StarMark className="size-6" />
      <span className="display text-[19px] leading-none">Frankie</span>
    </div>
  );
}

// LogoSlot is the 18px place for a sign-in provider's logo in a framed button
// (the mock's `.lg`): framed buttons hide icons, so it is a plain box.
export function LogoSlot() {
  return <span aria-hidden="true" className="mr-2.5 inline-block size-[18px] shrink-0 bg-bg outline-1 -outline-offset-1 outline-dashed outline-edge" />;
}
