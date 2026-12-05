import { useQuery } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { ActivityIcon } from "lucide-react";
import { issuesQuery, meQuery, runsQuery } from "@/api/queries";
import { navItems, settingsNavItems } from "@/components/app/nav";
import { useCurrentProject } from "@/components/app/project";
import { StatusBadge } from "@/components/app/StatusBadge";
import { TypeIcon } from "@/components/app/TypeIcon";
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList, CommandPopover } from "@/components/ui/command";
import { Kbd } from "@/components/ui/kbd";
import { paths } from "@/paths";
import { releaseName } from "@/releases";
import { previewCheckName } from "@/runs";

const RECENT_RUNS = 8;

// CommandPalette (the Search button, Cmd-K, Ctrl-K) jumps to a page, an issue
// of the current project by key or title, or a recent run. It drops down from
// the Search button and does not block the page (D229). The first match stays
// selected, so Enter opens it.
export function CommandPalette({ open, onOpenChange, anchor }: { open: boolean; onOpenChange: (o: boolean) => void; anchor: () => Element | null }) {
  const router = useRouter();
  const { project } = useCurrentProject();
  const me = useQuery(meQuery());
  const settings = settingsNavItems.filter((i) => !i.adminOnly || (me.data?.admin ?? false));
  const issues = useQuery({ ...issuesQuery(project?.name ?? ""), enabled: open && !!project }).data ?? [];
  const runs = (useQuery({ ...runsQuery(), enabled: open }).data ?? []).slice(0, RECENT_RUNS);
  const go = (href: string) => {
    onOpenChange(false);
    void router.navigate({ href });
  };
  return (
    <CommandPopover label="Search" open={open} onOpenChange={onOpenChange} anchor={anchor}>
      <Command loop label="Jump to an issue key, a run or a page">
        <label htmlFor="search-input" className="mono px-3 pt-2.5 text-[11px] font-semibold tracking-[0.06em] text-muted-fg uppercase">Jump to an issue key, a run or a page</label>
        <CommandInput id="search-input" placeholder={`${project?.key_prefix ?? "abc"}-12, a run id, or a page`} />
        <CommandList>
          <CommandEmpty>No issue, run or page matches.</CommandEmpty>
          <CommandGroup heading="Pages">
            {navItems.map((item) => (
              <CommandItem key={item.id} value={`page ${item.label}`} onSelect={() => go(item.href(project?.key_prefix))}>
                <item.icon className="size-4 text-muted-fg" />
                {item.label}
              </CommandItem>
            ))}
            {settings.map((item) => (
              <CommandItem key={item.id} value={`settings ${item.label}`} onSelect={() => go(item.href)}>
                <item.icon className="size-4 text-muted-fg" />
                Settings · {item.label}
              </CommandItem>
            ))}
          </CommandGroup>
          {issues.length > 0 && (
            <CommandGroup heading="Issues">
              {issues.map((i) => (
                <CommandItem key={i.key} value={`${i.key} ${i.title}`} onSelect={() => go(paths.issue(i.key))}>
                  <TypeIcon type={i.type} />
                  <span className="mono shrink-0 text-xs text-muted-fg">{i.key}</span>
                  <span className="min-w-0 flex-1 truncate">{i.title}</span>
                  <StatusBadge status={i.status} />
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          {runs.length > 0 && (
            <CommandGroup heading="Recent runs">
              {runs.map((r) => {
                const what = r.VerifyRunID ? `Verify run on ${r.VerifyTarget ?? "a target"}` : r.PreviewCheckID ? `preview check of ${previewCheckName(r)} ${r.PreviewCheckTitle ?? ""}`.trim()
                  : r.IssueKey ? `${r.IssueKey} ${r.IssueTitle}` : `release ${r.ReleaseVersion || releaseName({ sha: r.ReleaseSHA ?? "" }) || r.ReleaseID || ""}`;
                return (
                  <CommandItem key={r.ID} value={`run ${r.ID} ${what}`} onSelect={() => go(paths.run(r.ID))}>
                    <ActivityIcon className="size-4 text-muted-fg" />
                    <span className="min-w-0 flex-1 truncate">{r.PreviewCheckID || r.VerifyRunID ? "Run: " : "Run of "}{what}</span>
                    <StatusBadge status={r.Status} />
                  </CommandItem>
                );
              })}
            </CommandGroup>
          )}
        </CommandList>
      </Command>
      <p className="flex flex-wrap gap-x-4 gap-y-1.5 border-t border-line px-3 py-2 text-[12.5px] text-muted-fg pointer-coarse:hidden">
        <span><Kbd>⌘K</Kbd> or <Kbd>Ctrl K</Kbd> opens search anywhere</span>
        <span><Kbd>Esc</Kbd> closes</span>
      </p>
    </CommandPopover>
  );
}
