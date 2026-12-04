import { useQuery } from "@tanstack/react-query";
import { AlertTriangleIcon, ArchiveIcon, CheckIcon, InboxIcon, MergeIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useBacklogAction } from "@/api/mutations";
import { issuesQuery, meQuery } from "@/api/queries";
import { can } from "@/auth";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { ConfirmDestructive } from "@/components/app/ConfirmDestructive";
import { NewIssueDialog } from "@/components/app/new-issue-dialog";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { backlogDone, backlogRows, drafts, nextSort, type BacklogSort, type BacklogSortKey, type SpecFilter } from "@/backlog";
import { projectCrumb } from "@/crumbs";
import { canWriteIssues } from "@/issue-write";
import type { Confirmation } from "@/connections";
import type { Project } from "@/issues";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";

// BacklogPage is a project's drafts (D225, D227): searched, filtered by
// whether their spec is written and sorted, with the bulk actions on those
// selected: mark them ready, merge duplicates into the oldest, archive them.
export function BacklogPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Backlog" }]);
  return <Backlog key={project.name} project={project} />;
}

type Action = "ready" | "merge" | "archive";

const label = "mono block text-[11px] font-semibold tracking-[0.06em] text-muted-fg uppercase";

function Backlog({ project }: { project: Project }) {
  const issues = useQuery(issuesQuery(project.name));
  const me = useQuery(meQuery());
  const canReady = can(me.data, project.key_prefix, "specs.edit");
  const canClose = can(me.data, project.key_prefix, "issues.run");
  const writable = can(me.data, project.key_prefix, "issues.write") && canWriteIssues(project);
  const [query, setQuery] = useState("");
  const [spec, setSpec] = useState<SpecFilter>("any");
  const [sort, setSort] = useState<BacklogSort>({ key: "age", dir: 1 });
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [confirm, setConfirm] = useState<{ action: Action; keys: string[] } | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const [writing, setWriting] = useState(false);
  const act = useBacklogAction();

  const header = (
    <PageHeader
      title="Backlog"
      sub="Drafts waiting for a spec or a start"
      actions={writable && (
        <>
          <Button onClick={() => setWriting(true)}><PlusIcon className="size-3.5" />New draft</Button>
          <NewIssueDialog project={project} issues={issues.data ?? []} open={writing} onOpenChange={setWriting} />
        </>
      )}
    />
  );
  if (issues.isPending) return <div className="space-y-5">{header}<LoadingState rows={6} /></div>;
  if (!issues.data) {
    return <div className="space-y-5">{header}<ErrorState error={issues.error} what="the drafts" onRetry={() => void issues.refetch()} /></div>;
  }

  const total = drafts(issues.data).length;
  const rows = backlogRows(issues.data, { query, spec, sort, now: Date.now() });
  const shown = new Set(rows.map((r) => r.issue.key));
  const chosen = [...selected].filter((k) => shown.has(k));
  const all = rows.length > 0 && chosen.length === rows.length;

  const run = (action: Action, keys: string[]) => {
    setDone(null);
    act.mutate({ action, keys }, {
      onSuccess: (r) => { setDone(backlogDone(action, r)); setSelected(new Set()); },
    });
  };
  const ask = (action: Action) => {
    if (action === "ready") run(action, chosen);
    else setConfirm({ action, keys: [...chosen].sort((a, b) => Number(a.split("-").pop()) - Number(b.split("-").pop())) });
  };
  const confirmation = (c: NonNullable<typeof confirm>): Confirmation => c.action === "archive"
    ? {
        title: c.keys.length === 1 ? `Archive ${c.keys[0]}?` : `Archive ${c.keys.length} drafts?`,
        lines: [`${c.keys.join(", ")} ${c.keys.length === 1 ? "is" : "are"} canceled with "Archived from the backlog.", and ${c.keys.length === 1 ? "its issue closes" : "their issues close"} at the git host.`],
        blocked: false, typeToConfirm: null, confirmLabel: "Archive",
      }
    : {
        title: `Merge ${c.keys.length} drafts?`,
        lines: [
          `${c.keys[0]} stays, the oldest. ${c.keys.slice(1).join(", ")} ${c.keys.length === 2 ? "is" : "are"} canceled as its duplicate${c.keys.length === 2 ? "" : "s"}.`,
          `${c.keys[0]} gets a comment with what each of them said.`,
        ],
        blocked: false, typeToConfirm: null, confirmLabel: "Merge",
      };
  const th = (key: BacklogSortKey, text: string, right = false) => (
    <th scope="col" aria-sort={sort.key === key ? (sort.dir === 1 ? "ascending" : "descending") : "none"} className={cn("px-2 py-2 font-medium whitespace-nowrap", right && "text-right")}>
      <button type="button" onClick={() => setSort((s) => nextSort(s, key))} className="inline-flex cursor-pointer items-center gap-1.5 tracking-wider uppercase hover:text-fg">
        {text}<span aria-hidden="true" className="text-[10px]">{sort.key === key ? (sort.dir === 1 ? "▲" : "▼") : "◇"}</span>
      </button>
    </th>
  );

  return (
    <div className="space-y-5">
      {header}
      {act.error && (
        <Alert tone="bad">
          <AlertTriangleIcon className="size-4" />
          <div className="min-w-0 [overflow-wrap:anywhere]">Nothing changed: {act.error.message}</div>
        </Alert>
      )}
      {done && (
        <Alert tone="ok">
          <CheckIcon className="size-4" />
          <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">{done}</div>
          <Button variant="ghost" size="sm" onClick={() => setDone(null)}>Dismiss</Button>
        </Alert>
      )}
      {total === 0 ? (
        <EmptyState icon={<InboxIcon className="size-6" />} title="No drafts">
          Every issue of {project.name} is ready, running or finished. New issues from the git host arrive here as drafts; <AppLink href={paths.board(project.key_prefix)} className="text-primary underline underline-offset-2">the board</AppLink> shows the rest.
        </EmptyState>
      ) : (
        <>
          <div className="flex flex-wrap items-end gap-2">
            <label className="block max-w-[360px] min-w-0 flex-[1_1_240px] space-y-1">
              <span className={label}>Search drafts</span>
              <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Key, title or label" />
            </label>
            <label className="block flex-[0_1_170px] space-y-1">
              <span className={label}>Spec</span>
              <select
                value={spec}
                onChange={(e) => setSpec(e.target.value as SpecFilter)}
                className="flex h-8 w-full cursor-pointer border border-edge bg-bg px-2 text-[13px] text-fg pointer-coarse:min-h-11"
              >
                <option value="any">Any spec</option>
                <option value="none">No spec</option>
                <option value="written">Spec written</option>
              </select>
            </label>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-muted-fg"><b className="text-fg">{total}</b> {total === 1 ? "draft" : "drafts"} · showing {rows.length}</span>
            <span className="flex-1" />
            {canReady && (
              <Button size="sm" disabled={chosen.length === 0 || act.isPending} onClick={() => ask("ready")}>
                <CheckIcon className="size-3" />Mark ready ({chosen.length})
              </Button>
            )}
            {canClose && (
              <>
                <Button size="sm" variant="outline" disabled={chosen.length < 2 || act.isPending} onClick={() => ask("merge")}>
                  <MergeIcon className="size-3" />Merge duplicates ({chosen.length})
                </Button>
                <Button size="sm" variant="destructive" disabled={chosen.length === 0 || act.isPending} onClick={() => ask("archive")}>
                  <ArchiveIcon className="size-3" />Archive ({chosen.length})
                </Button>
              </>
            )}
          </div>
          <Card className="overflow-hidden">
            <div tabIndex={0} role="region" aria-label="Drafts table" className="scroll-thin overflow-x-auto">
              <table className="w-full min-w-[560px] text-[13px]">
                <thead className="border-b border-line text-left text-xs2 tracking-wider text-muted-fg uppercase">
                  <tr>
                    <th scope="col" className="w-10 px-3 py-2">
                      <Checkbox
                        aria-label="Select all drafts"
                        checked={all ? true : chosen.length > 0 ? "indeterminate" : false}
                        onCheckedChange={(v) => setSelected(v === true ? new Set(rows.map((r) => r.issue.key)) : new Set())}
                      />
                    </th>
                    {th("key", "Key")}
                    {th("title", "Title")}
                    <th scope="col" className="px-2 py-2 font-medium">Labels</th>
                    {th("spec", "Spec")}
                    {th("age", "Age", true)}
                  </tr>
                </thead>
                <tbody>
                  {rows.map(({ issue: i, age }) => (
                    <tr key={i.key} data-state={selected.has(i.key) ? "selected" : undefined} className="border-b border-line last:border-0 hover:bg-hover data-[state=selected]:bg-primary-soft/60">
                      <td className="px-3 py-2">
                        <Checkbox
                          aria-label={`Select ${i.key}`}
                          checked={selected.has(i.key)}
                          onCheckedChange={(v) => setSelected((s) => { const n = new Set(s); if (v === true) n.add(i.key); else n.delete(i.key); return n; })}
                        />
                      </td>
                      <td className="mono px-2 py-2 text-xs whitespace-nowrap text-muted-fg">{i.key}</td>
                      <td className="px-2 py-2"><AppLink href={paths.issue(i.key)} className="[overflow-wrap:anywhere] hover:underline">{i.title}</AppLink></td>
                      <td className="mono px-2 py-2 text-xs text-muted-fg">{i.labels.join(", ") || "-"}</td>
                      <td className="px-2 py-2">{i.has_spec ? <Badge tone="ok">spec written</Badge> : <Badge tone="neutral">no spec</Badge>}</td>
                      <td className="tnum px-2 py-2 pr-3 text-right whitespace-nowrap">{age}d</td>
                    </tr>
                  ))}
                  {rows.length === 0 && (
                    <tr><td colSpan={6} className="px-3 py-6 text-center text-xs text-muted-fg">No draft matches.</td></tr>
                  )}
                </tbody>
              </table>
            </div>
          </Card>
        </>
      )}
      <ConfirmDestructive
        confirmation={confirm && confirmation(confirm)}
        pending={act.isPending}
        onConfirm={() => { if (confirm) run(confirm.action, confirm.keys); setConfirm(null); }}
        onCancel={() => setConfirm(null)}
      />
    </div>
  );
}
