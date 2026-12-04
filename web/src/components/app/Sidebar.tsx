import { useQuery } from "@tanstack/react-query";
import { useRouterState } from "@tanstack/react-router";
import { SearchIcon } from "lucide-react";
import { approvalsQuery, plansQuery, questionsQuery, specsQuery } from "@/api/queries";
import { AccountMenu, ThemeButton } from "@/components/app/AccountMenu";
import { AppLink } from "@/components/app/AppLink";
import { activeNav, navItems, phoneTab, type PhoneTab } from "@/components/app/nav";
import { useCurrentProject } from "@/components/app/project";
import { ProjectSwitcher } from "@/components/app/ProjectSwitcher";
import { StarMark } from "@/components/app/StarMark";
import { cn } from "@/lib/utils";

// useWaiting counts what waits for a person: human gates, questions, specs and plans.
export function useWaiting(): number {
  const gates = useQuery(approvalsQuery()).data?.length ?? 0;
  const questions = useQuery(questionsQuery()).data?.length ?? 0;
  const specs = useQuery(specsQuery()).data?.length ?? 0;
  const plans = useQuery(plansQuery()).data?.length ?? 0;
  return gates + questions + specs + plans;
}

// WaitingCount is the approvals count, with the heartbeat ring (D223).
function WaitingCount({ n }: { n: number }) {
  return (
    <span data-slot="waiting-count" className="tnum mono relative inline-grid h-[18px] min-w-5 place-items-center bg-accent px-[5px] text-xs font-semibold text-accent-fg">
      {n}<span className="sr-only"> waiting</span>
      <span aria-hidden="true" className="heartbeat absolute -inset-[3px] outline-2 outline-accent" />
    </span>
  );
}

// SearchButton opens and closes the search dropdown below it (Cmd-K too).
function SearchButton({ onSearch, className }: { onSearch: () => void; className?: string }) {
  return (
    <button
      type="button"
      data-search
      aria-haspopup="true"
      onClick={onSearch}
      className={cn("flex min-h-[34px] w-full cursor-pointer items-center gap-2.5 border border-edge bg-bg px-2.5 py-1.5 text-[13px] font-medium text-muted-fg hover:text-fg", className)}
    >
      <SearchIcon className="size-4 shrink-0 text-primary" strokeWidth={2} />
      <span className="truncate">Search</span>
    </button>
  );
}

function ProjectHead({ className }: { className?: string }) {
  const { project, projects, failed, loading } = useCurrentProject();
  return (
    <div className={cn("flex items-center gap-2", className)}>
      <AppLink href="/" aria-label="Frankie" className="grid h-9 w-[34px] shrink-0 place-items-center">
        <StarMark className="size-[26px]" />
      </AppLink>
      <ProjectSwitcher project={project} projects={projects} failed={failed} loading={loading} />
    </div>
  );
}

const navLink = "flex min-h-[34px] w-full items-center gap-2 px-2.5 py-1.5 text-[13.5px] font-medium";
const navActive = "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)] [&>svg]:text-primary";
const navIdle = "text-fg hover:bg-hover [&>svg]:text-muted-fg";

// Sidebar is the desktop frame's left column (D225): the mark and the project
// button, search, the project's pages, and at its foot the account menu, which
// holds the settings, and the theme button.
export function Sidebar({ onSearch }: { onSearch: () => void }) {
  const { project } = useCurrentProject();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const active = activeNav(path);
  const waiting = useWaiting();

  return (
    <div className="flex h-full flex-col gap-3 border-r border-line bg-sidebar px-3 py-3.5">
      <ProjectHead />
      <nav aria-label="Main">
        <SearchButton onSearch={onSearch} className="mb-2" />
        <ul className="space-y-0.5">
          {navItems.map((item) => (
            <li key={item.id}>
              <AppLink
                href={item.href(project?.key_prefix)}
                aria-current={active === item.id ? "page" : undefined}
                className={cn(navLink, active === item.id ? navActive : navIdle)}
              >
                <item.icon className="size-4 shrink-0" />
                {item.label}
                {item.id === "approvals" && waiting > 0 && <span className="ml-auto"><WaitingCount n={waiting} /></span>}
              </AppLink>
            </li>
          ))}
        </ul>
      </nav>
      <div className="mt-auto flex items-center gap-1.5">
        <AccountMenu />
        <ThemeButton />
      </div>
    </div>
  );
}

const tabs: { id: Exclude<PhoneTab, "account">; label: string }[] = [
  { id: "board", label: "Board" }, { id: "approvals", label: "Approvals" }, { id: "queue", label: "Queue" }, { id: "releases", label: "Releases" },
];

// PhoneHead is the phone frame's top bar (D225): the mark and the project button.
export function PhoneHead({ className }: { className?: string }) {
  return (
    <div className={cn("sticky top-0 z-30 border-b border-line bg-card px-3 py-2", className)}  style={{ paddingLeft: "max(12px, env(safe-area-inset-left, 0px))", paddingRight: "max(12px, env(safe-area-inset-right, 0px))" }}>
      <ProjectHead />
    </div>
  );
}

// PhoneTabs is the phone frame's bar at the foot of the screen (D225): search,
// then the account menu and the four pages a person checks most; the other
// pages are a search away.
export function PhoneTabs({ onSearch, className }: { onSearch: () => void; className?: string }) {
  const { project } = useCurrentProject();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const on = phoneTab(path);
  const active = activeNav(path);
  const waiting = useWaiting();
  return (
    <nav aria-label="Main" className={cn("sticky bottom-0 z-30 grid grid-cols-5 border-t border-line bg-card", className)} style={{ paddingBottom: "env(safe-area-inset-bottom, 0px)" }}>
      <SearchButton onSearch={onSearch} className="col-span-5 mx-2.5 mt-2 mb-0.5 w-auto min-h-11 text-sm" />
      <AccountMenu variant="tab" />
      {tabs.map((t) => {
        const item = navItems.find((i) => i.id === t.id)!;
        return (
          <AppLink
            key={t.id}
            href={item.href(project?.key_prefix)}
            aria-current={active === t.id ? "page" : undefined}
            className={cn("flex min-h-14 flex-col items-center justify-center gap-[5px] px-0.5 py-1.5 text-center text-xs font-medium",
              on === t.id ? "bg-primary-soft text-primary shadow-[inset_0_3px_0_var(--primary)]" : "text-fg [&>svg]:text-muted-fg")}
          >
            {t.id === "approvals" && waiting > 0 ? <WaitingCount n={waiting} /> : <item.icon className="size-[18px] shrink-0" />}
            {t.label}
          </AppLink>
        );
      })}
    </nav>
  );
}
