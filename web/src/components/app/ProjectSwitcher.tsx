import { useQuery } from "@tanstack/react-query";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import { FolderKanbanIcon } from "lucide-react";
import { meQuery } from "@/api/queries";
import { switchProjectHref } from "@/components/app/nav";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { projectTitle } from "@/crumbs";
import type { Project } from "@/issues";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import { saveLastProject } from "@/prefs";

// projectState is what the project menu says of a project (D225): how many
// of its issues have a run going, or idle.
export function projectState(p: Pick<Project, "issues_by_status">): string {
  const s = p.issues_by_status ?? {};
  const n = (s.running ?? 0) + (s.awaiting_human ?? 0);
  return n > 0 ? `${n} running` : "idle";
}

// ProjectSwitcher is the project button beside the mark (D225): it names the
// project the board, runs and releases show, and opens the projects to switch
// to, each with its state. The choice is remembered (frankie.project).
export function ProjectSwitcher({ project, projects, failed, loading, onNavigate }: {
  project: Project | undefined; projects: Project[]; failed: boolean; loading: boolean; onNavigate?: () => void;
}) {
  const navigate = useNavigate();
  const href = useRouterState({ select: (s) => s.location.href });
  const admin = useQuery(meQuery()).data?.admin ?? false;
  const go = (to: string) => {
    onNavigate?.();
    void navigate({ href: to });
  };
  const name = project ? projectTitle(project) : loading ? "Projects" : "No project";
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        className="mono flex min-h-9 min-w-0 flex-1 cursor-pointer items-center justify-between gap-2 bg-primary-soft px-2.5 py-1.5 text-left text-[11.5px] font-semibold tracking-[0.04em] text-primary uppercase pointer-coarse:min-h-11"
      >
        <span className="min-w-0 truncate">{project ? `${project.key_prefix} · ${name}` : name}</span>
        <span aria-hidden="true">▾</span>
        <span className="sr-only">{project ? " project, change" : failed ? ": the projects did not load" : ": pick one"}</span>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-[300px] max-w-[calc(100vw-16px)] p-1.5">
        <DropdownMenuLabel className="mono text-[11px] font-semibold tracking-[0.06em] uppercase">Projects</DropdownMenuLabel>
        {projects.map((p) => {
          const current = p.key_prefix === project?.key_prefix;
          return (
            <DropdownMenuItem
              key={p.id}
              onSelect={() => {
                saveLastProject(p.key_prefix);
                go(switchProjectHref(href, p.key_prefix));
              }}
              className={cn("min-h-[34px] items-baseline gap-2.5 pointer-coarse:min-h-11", current && "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]")}
            >
              <span className="mono text-xs text-muted-fg">{p.key_prefix}</span>
              <span className="min-w-0 flex-1 truncate">{projectTitle(p)}</span>
              <span className="text-xs text-muted-fg">{projectState(p)}</span>
            </DropdownMenuItem>
          );
        })}
        {projects.length === 0 && <div className="px-2 py-1.5 text-xs text-muted-fg">{loading ? "Loading the projects." : failed ? "The projects did not load." : "No projects yet."}</div>}
        {admin && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => go(paths.projects())} className="min-h-[34px] pointer-coarse:min-h-11">
              <FolderKanbanIcon className="size-4 text-primary" />Manage projects
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
