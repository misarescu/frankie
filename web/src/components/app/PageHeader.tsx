import type { ReactNode } from "react";
import { Kicker } from "@/components/app/Breadcrumbs";

// PageHeader is a page's title, with where it sits above (D225), what it
// shows beneath and its actions on the right.
export function PageHeader({ title, sub, icon, actions }: { title: ReactNode; sub?: ReactNode; icon?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2.5">
      <div className="min-w-0 flex-[1_1_280px]">
        <Kicker />
        <h1 className="flex min-w-0 items-center gap-2 display text-[21px] leading-tight sm:text-2xl [overflow-wrap:anywhere]">{icon}{title}</h1>
        {sub && <div className="mt-1 text-[13.5px] text-muted-fg">{sub}</div>}
      </div>
      {actions && <div className="flex max-w-full min-w-0 flex-wrap items-center gap-2">{actions}</div>}
    </div>
  );
}
