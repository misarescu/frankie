import { useQuery } from "@tanstack/react-query";
import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import { issuesQuery, projectsQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { issueChain, kickerCrumbs, pageTitle, type Crumb } from "@/crumbs";
import { findProject, keyPrefix } from "@/issues";

const CrumbsContext = createContext<{ crumbs: Crumb[]; set: (c: Crumb[]) => void }>({ crumbs: [], set: () => {} });

export function CrumbsProvider({ children }: { children: ReactNode }) {
  const [crumbs, set] = useState<Crumb[]>([]);
  return <CrumbsContext.Provider value={{ crumbs, set }}>{children}</CrumbsContext.Provider>;
}

// useCrumbs sets the header's breadcrumbs while the calling page shows.
export function useCrumbs(crumbs: Crumb[]): void {
  const { set } = useContext(CrumbsContext);
  const key = JSON.stringify(crumbs);
  useEffect(() => {
    set(JSON.parse(key) as Crumb[]);
    return () => set([]);
  }, [key, set]);
}

// useIssueCrumbs sets the crumbs down to an issue (project > epic > story >
// task), then tail: the run page adds its run and step. title is the issue's
// own, for before the project's issue list has loaded.
export function useIssueCrumbs(key: string, opts: { title?: string; tail?: Crumb[] } = {}): void {
  const project = findProject(useQuery(projectsQuery()).data ?? [], keyPrefix(key));
  const issues = useQuery({ ...issuesQuery(project?.name ?? ""), enabled: !!project }).data ?? [];
  const tail = opts.tail ?? [];
  useCrumbs([...issueChain(project, issues, key, { titles: tail.length === 0, title: opts.title, linkLast: tail.length > 0 }), ...tail]);
}

// PageTitle names the page in the browser's tab from its crumbs.
export function PageTitle() {
  const { crumbs } = useContext(CrumbsContext);
  useEffect(() => { document.title = pageTitle(crumbs); }, [crumbs]);
  return null;
}

// Kicker is the line above a page's title (D225): where the page sits, from
// its crumbs, without the project (the sidebar names it) and without the page
// itself; each part a link. Empty for a page that sits nowhere else.
export function Kicker() {
  const { crumbs } = useContext(CrumbsContext);
  const parts = kickerCrumbs(crumbs);
  if (parts.length === 0) return null;
  return (
    <nav aria-label="Breadcrumb" className="mono mb-0.5 text-xs font-medium text-muted-fg [overflow-wrap:anywhere]">
      {parts.map((c, n) => (
        <span key={n}>
          {n > 0 && <span aria-hidden="true"> · </span>}
          <AppLink href={c.href!} className="hover:text-primary hover:underline">{c.label}</AppLink>
        </span>
      ))}
    </nav>
  );
}

// KickerLine is the same line with parts a page names itself (the issue's
// "vfy-11 · task · part of vfy-9", the run's "run 3f2a · vfy-11 · feature").
export function KickerLine({ children }: { children: ReactNode }) {
  return <div className="mono mb-0.5 text-xs font-medium text-muted-fg [overflow-wrap:anywhere]">{children}</div>;
}
