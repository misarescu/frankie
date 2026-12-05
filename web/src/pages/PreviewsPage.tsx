import { useQuery } from "@tanstack/react-query";
import { EyeIcon, ExternalLinkIcon } from "lucide-react";
import { useExtendPreview, useRemovePreview } from "@/api/mutations";
import { meQuery, previewsQuery } from "@/api/queries";
import { can } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { useConfirm } from "@/components/app/ConfirmDestructive";
import { PageHeader } from "@/components/app/PageHeader";
import { Note, RowList, SectionHead } from "@/components/app/plate";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { projectCrumb } from "@/crumbs";
import { ago, formatWhen, shortSHA } from "@/format";
import { canExtend, canRemove, entryHref, expiresIn, groupPreviews, oldestPreview, removeConfirmation, removeReason, statusLabel, statusTone, ttlLabel, type Preview } from "@/previews";

// PreviewsPage lists a project's preview environments (M20.1, D219, D264): each
// open change request's environment with the address people open, what it runs,
// how long it has left (a person extends it) and a way to take it down, then the
// queue of those waiting for room, and the latest removed ones.
export function PreviewsPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Previews" }]);
  const q = useQuery(previewsQuery(project.key_prefix));
  const me = useQuery(meQuery()).data;
  const may = can(me, project.key_prefix, "issues.run");

  const header = <PageHeader title="Previews" sub={`${project.name} · environments of open change requests`} />;
  if (q.isPending) return <div className="space-y-3.5">{header}<LoadingState rows={3} /></div>;
  if (q.isError && !q.data) {
    return <div className="space-y-3.5">{header}<ErrorState error={q.error} what="the previews" onRetry={() => void q.refetch()} /></div>;
  }
  const { previews, ttl_seconds: ttl } = q.data;
  const { active, queued, removed } = groupPreviews(previews);
  const oldest = oldestPreview(previews);

  return (
    <div className="space-y-3.5">
      {header}
      {q.isError && <Alert tone="warn">Could not refresh the previews: {q.error.message}. Showing what loaded last.</Alert>}
      {active.length === 0 && queued.length === 0 ? (
        <EmptyState icon={<EyeIcon className="size-6" />} title="No previews">
          A change request that touches the project gets an environment here once it opens, and keeps it until it merges, closes or expires.
        </EmptyState>
      ) : (
        <ul className="grid gap-3">
          {active.map((p) => <li key={p.key}><PreviewCard preview={p} project={project.key_prefix} ttl={ttl} may={may} /></li>)}
        </ul>
      )}
      {queued.length > 0 && (
        <section aria-label="Preview queue">
          <SectionHead>Queue</SectionHead>
          <Note className="mt-0 mb-2">These wait for a free place; removing the oldest preview lets the first of them start.</Note>
          <RowList>
            {queued.map((p) => <QueuedRow key={p.key} preview={p} project={project.key_prefix} may={may} oldest={p.queue_position === 1 ? oldest : undefined} />)}
          </RowList>
        </section>
      )}
      {removed.length > 0 && (
        <section aria-label="Removed previews">
          <SectionHead>Removed</SectionHead>
          <RowList>
            {removed.map((p) => (
              <li key={p.key}>
                <span className="mono font-bold">{p.key}</span>
                <span className="text-[13px] text-muted-fg">{removeReason(p.remove_reason)}{p.removed_at && <> · <time dateTime={p.removed_at} title={formatWhen(p.removed_at)}>{ago(p.removed_at)}</time></>}</span>
                <span className="ml-auto"><CrLinks preview={p} /></span>
              </li>
            ))}
          </RowList>
        </section>
      )}
    </div>
  );
}

function CrLinks({ preview }: { preview: Preview }) {
  return (
    <span className="flex flex-wrap gap-x-2.5 text-[13px]">
      {preview.change_requests.map((c) => (
        c.url
          ? <a key={`${c.repo}#${c.number}`} href={c.url} target="_blank" rel="noreferrer" className="link inline-block min-h-6 py-0.5">{c.repo}#{c.number}</a>
          : <span key={`${c.repo}#${c.number}`} className="mono text-muted-fg">{c.repo}#{c.number}</span>
      ))}
    </span>
  );
}

function PreviewCard({ preview: p, project, ttl, may }: { preview: Preview; project: string; ttl: number; may: boolean }) {
  const extend = useExtendPreview();
  const remove = useRemovePreview();
  const confirm = useConfirm();
  const href = entryHref(p);
  const left = expiresIn(p.expires_at);
  return (
    <Card className="space-y-2.5 p-3.5" data-testid={`preview-${p.key}`}>
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1.5">
        <h2 className="display min-w-0 text-[15px] leading-5 [overflow-wrap:anywhere]">{p.key}</h2>
        <Badge tone={statusTone[p.status]}>{statusLabel[p.status]}</Badge>
        <span className="ml-auto text-[13px] text-muted-fg">
          {left === "expired" ? "expired" : <>expires in <time dateTime={p.expires_at} title={formatWhen(p.expires_at)} className="font-bold text-fg">{left}</time></>}
        </span>
      </div>
      {p.entries.length > 0 && (
        <ul className="flex flex-wrap gap-x-4 gap-y-1">
          {p.entries.map((e) => (
            <li key={e.name} className="min-w-0">
              {e.url && p.status === "ready"
                ? <a href={e.url} target="_blank" rel="noreferrer" className="link inline-flex min-h-6 items-center gap-1 py-0.5 [overflow-wrap:anywhere]">{e.url.replace(/^https:\/\//, "")}<ExternalLinkIcon className="size-3.5" aria-hidden /></a>
                : <span className="mono text-[13px] text-muted-fg [overflow-wrap:anywhere]">{e.url ? e.url.replace(/^https:\/\//, "") : e.name}</span>}
              {p.entries.length > 1 && <span className="ml-1.5 text-xs text-muted-fg">{e.name}</span>}
            </li>
          ))}
        </ul>
      )}
      {p.error && <div className="text-xs text-bad [overflow-wrap:anywhere]">Failed: {p.error}</div>}
      <dl className="grid gap-x-4 gap-y-1 text-[13px] sm:grid-cols-[auto_1fr]">
        <dt className="field-label">Change requests</dt>
        <dd><CrLinks preview={p} /></dd>
        <dt className="field-label">Heads</dt>
        <dd className="flex flex-wrap gap-x-3 gap-y-0.5">
          {p.heads.map((h) => (
            <span key={h.repo} className="mono text-xs" title={h.base ? "the repository's base branch: the change does not touch it" : h.deployed ? "deployed" : "waiting to deploy"}>
              {h.repo.split("/").pop()}@{shortSHA(h.sha)}{h.base ? " (base)" : !h.deployed && p.status !== "queued" ? " (pending)" : ""}
            </span>
          ))}
        </dd>
        <dt className="field-label">Last push</dt>
        <dd><time dateTime={p.last_push_at} title={formatWhen(p.last_push_at)}>{ago(p.last_push_at)}</time></dd>
      </dl>
      {may && (
        <div className="flex flex-wrap items-center gap-2">
          {canExtend(p) && (
            <Button size="sm" variant="outline" disabled={extend.isPending} onClick={() => extend.mutate({ project, key: p.key })}>
              {extend.isPending ? "Extending…" : `Extend by ${ttlLabel(ttl)}`}
            </Button>
          )}
          {canRemove(p) && (
            <Button size="sm" variant="outline" disabled={remove.isPending} onClick={() => confirm(removeConfirmation(p), () => remove.mutate({ project, key: p.key }))}>
              Remove
            </Button>
          )}
        </div>
      )}
      <WriteError error={extend.error} what="extend the preview" />
      <WriteError error={remove.error} what="remove the preview" />
    </Card>
  );
}

function QueuedRow({ preview: p, project, may, oldest }: { preview: Preview; project: string; may: boolean; oldest?: Preview }) {
  const remove = useRemovePreview();
  const confirm = useConfirm();
  return (
    <li>
      <span className="mono text-[13px] text-muted-fg">#{p.queue_position}</span>
      <span className="mono font-bold">{p.key}</span>
      <CrLinks preview={p} />
      {p.queued_at && <span className="text-[13px] text-muted-fg">waiting since {ago(p.queued_at)}</span>}
      {may && (
        <span className="ml-auto flex flex-wrap items-center gap-2">
          {oldest && (
            <Button size="sm" variant="outline" disabled={remove.isPending} onClick={() => confirm(removeConfirmation(oldest), () => remove.mutate({ project, key: oldest.key }))}>
              Remove oldest ({oldest.key})
            </Button>
          )}
          <Button size="sm" variant="outline" disabled={remove.isPending} onClick={() => remove.mutate({ project, key: p.key })}>Leave queue</Button>
        </span>
      )}
      <WriteError error={remove.error} what="remove the preview" className="basis-full" />
    </li>
  );
}
