import { useQuery } from "@tanstack/react-query";
import { useRouterState } from "@tanstack/react-router";
import { approvalsQuery, meQuery, plansQuery, questionsQuery, specsQuery } from "@/api/queries";
import { AccountMenu } from "@/components/app/AccountMenu";
import { AppLink } from "@/components/app/AppLink";
import { activeNav, navItems, settingsNavItems } from "@/components/app/nav";
import { useCurrentProject } from "@/components/app/project";
import { ProjectSwitcher } from "@/components/app/ProjectSwitcher";
import { StarMark } from "@/components/app/StarMark";
import { Divider } from "@/components/ui/divider";
import { cn } from "@/lib/utils";

// useWaiting counts what waits for a person: human gates, questions, specs and plans.
export function useWaiting(): number {
  const gates = useQuery(approvalsQuery()).data?.length ?? 0;
  const questions = useQuery(questionsQuery()).data?.length ?? 0;
  const specs = useQuery(specsQuery()).data?.length ?? 0;
  const plans = useQuery(plansQuery()).data?.length ?? 0;
  return gates + questions + specs + plans;
}

const navLink = "flex w-full items-center gap-2.5 px-2.5 py-1.5 text-[13px] font-medium pointer-coarse:min-h-11";
const navActive = "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]";
const navIdle = "text-muted-fg hover:bg-hover hover:text-fg";

// Sidebar: the project switcher, the pages, settings links and, at its foot,
// the signed-in user menu. At phone width it is the drawer's content.
export function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  const { project, projects, failed, loading } = useCurrentProject();
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const path = useRouterState({ select: (s) => s.location.pathname });
  const active = activeNav(path);
  const waiting = useWaiting();
  const settings = settingsNavItems.filter((item) => !item.adminOnly || admin);

  return (
    <div className="flex h-full flex-col gap-4 bg-sidebar px-3 py-4" style={{ paddingLeft: "max(12px, env(safe-area-inset-left, 0px))" }}>
      <AppLink href="/" onClick={onNavigate} className="flex w-fit items-center gap-2 px-2">
        <StarMark />
        <span className="display text-[19px] leading-none">Frankie</span>
      </AppLink>
      <ProjectSwitcher project={project} projects={projects} failed={failed} loading={loading} onNavigate={onNavigate} />
      <nav aria-label="Main">
        <ul className="space-y-0.5">
          {navItems.map((item) => (
            <li key={item.id}>
              <AppLink
                href={item.href(project?.key_prefix)}
                onClick={onNavigate}
                aria-current={active === item.id ? "page" : undefined}
                className={cn(navLink, active === item.id ? navActive : navIdle)}
              >
                <item.icon className="size-4 shrink-0" />
                {item.label}
                {item.id === "approvals" && waiting > 0 && (
                  <span className="tnum mono relative ml-auto inline-grid h-[18px] min-w-5 place-items-center bg-accent px-[5px] text-xs font-semibold text-accent-fg" aria-label={`${waiting} waiting`}>
                    {waiting}
                    <span aria-hidden="true" className="heartbeat absolute -inset-[3px] outline-2 outline-accent" />
                  </span>
                )}
              </AppLink>
            </li>
          ))}
        </ul>
      </nav>
      <Divider className="my-0" />
      <nav aria-label="Settings">
        <div className="mono px-2.5 pb-1 text-[11px] font-semibold tracking-[0.06em] text-muted-fg uppercase">Settings</div>
        <ul className="space-y-0.5">
          {settings.map((item) => (
            <li key={item.id}>
              <AppLink
                href={item.href}
                onClick={onNavigate}
                aria-current={active === item.id ? "page" : undefined}
                className={cn(navLink, active === item.id ? navActive : navIdle)}
              >
                <item.icon className="size-4 shrink-0" />
                {item.label}
              </AppLink>
            </li>
          ))}
        </ul>
      </nav>
      <div className="mt-auto">
        <AccountMenu onNavigate={onNavigate} />
      </div>
    </div>
  );
}
