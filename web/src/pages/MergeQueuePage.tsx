import { useQuery } from "@tanstack/react-query";
import { GitMergeIcon } from "lucide-react";
import type { ReactNode } from "react";
import { meQuery, mergeQueueQuery } from "@/api/queries";
import { can } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { IssueLink } from "@/components/app/IssueLink";
import { PageHeader } from "@/components/app/PageHeader";
import { QueueDoing } from "@/components/app/queue-doing";
import { QueueMerged } from "@/components/app/queue-merged";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import { Card } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { projectCrumb } from "@/crumbs";
import { ago, formatWhen, shortSHA } from "@/format";
import { batchTitle, checksSummary, checkTone, doingNow, fillingNote, queueAction, queueBadge, queueSince, setNote, splitBatch, type QueueEntry, type RepoQueue } from "@/mergequeue";

// MergeQueuePage shows a project's merge queue (D156): each change request
// waiting to merge, in the order it merges, with what the queue is doing with
// it or waiting on and since when, what it does now above (D225) and what it
// merged last below, which a person reverts from here (D228). It refetches
// every 5 seconds.
export function MergeQueuePage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Merge queue" }]);
  const queue = useQuery(mergeQueueQuery(project.key_prefix));
  const canRevert = can(useQuery(meQuery()).data, project.key_prefix, "gates.changes");

  const base = queue.data?.base_branch;
  const batchMax = Math.max(0, ...(queue.data?.entries ?? []).map((e) => e.batch_size ?? 0));
  const header = <PageHeader title="Merge queue" sub={<>{base && <>into <b className="font-semibold text-fg">{base}</b> · </>}{batchMax > 1 ? `batches of up to ${batchMax}, tested together before they merge` : "in the order they arrive: branch update, gates, the repo's CI, then the merge"}</>} />;
  if (queue.isPending) return <div className="space-y-3.5">{header}<LoadingState rows={3} /></div>;
  if (queue.isError && !queue.data) {
    return <div className="space-y-3.5">{header}<ErrorState error={queue.error} what="the merge queue" onRetry={() => void queue.refetch()} /></div>;
  }
  const q = queue.data;
  // A project of several repositories has a queue for each (M15, D179).
  const queues: RepoQueue[] = q.queues && q.queues.length > 1 ? q.queues : [];

  if (queues.length > 0) {
    return (
      <div className="space-y-3.5">
        {header}
        {queue.isError && <Alert tone="warn">Could not refresh the merge queue: {queue.error.message}. Showing what loaded last.</Alert>}
        {queues.map((rq) => (
          <section key={rq.repo} className="space-y-2" aria-label={`Queue of ${rq.repo}`}>
            <p className="text-[13px] text-muted-fg">
              <span className="mono">{rq.repo}</span>{rq.base_branch && <> into <span className="mono">{rq.base_branch}</span></>}
            </p>
            <Filling until={rq.filling_until} />
            {rq.entries.length > 0 && <DoingNow entries={rq.entries} base={rq.base_branch} />}
            {rq.entries.length === 0 ? <p className="text-[13px] text-muted-fg">Empty.</p> : <QueueEntries entries={rq.entries} base={rq.base_branch} />}
          </section>
        ))}
        <QueueMerged merged={q.merged ?? []} base={q.base_branch} canRevert={canRevert} />
      </div>
    );
  }

  return (
    <div className="space-y-3.5">
      {header}
      {queue.isError && <Alert tone="warn">Could not refresh the merge queue: {queue.error.message}. Showing what loaded last.</Alert>}
      {q.repo && (
        <p className="text-[13px] text-muted-fg">
          <span className="mono">{q.repo}</span>{q.base_branch && <> into <span className="mono">{q.base_branch}</span></>}
          {q.source === "database" && <span> (read from the change requests the database records, without the queue workflow)</span>}
        </p>
      )}
      <Filling until={q.filling_until} />
      <DoingNow entries={q.entries} base={q.base_branch} />
      {q.entries.length === 0 ? (
        <EmptyState icon={<GitMergeIcon className="size-6" />} title="The merge queue is empty">
          {q.repo ? "A change request joins it when its issue's run reaches the enqueue step." : "This project has no repository, so it has no merge queue."}
        </EmptyState>
      ) : (
        <QueueEntries entries={q.entries} base={q.base_branch} />
      )}
      <QueueMerged merged={q.merged ?? []} base={q.base_branch} canRevert={canRevert} />
    </div>
  );
}

function DoingNow({ entries, base }: { entries: QueueEntry[]; base?: string }) {
  const d = doingNow(entries);
  return d ? <QueueDoing doing={d} base={base} /> : null;
}

// QueueEntries is one repository's queue: a table, and cards at phone width.
function QueueEntries({ entries, base }: { entries: QueueEntry[]; base?: string }) {
  const { batch, rest } = splitBatch(entries);
  return (
    <div className="space-y-3">
      {batch.length > 0 && (
        <section aria-label={batchTitle(batch.length)} className="space-y-2 rounded-lg border border-primary/40 bg-primary/5 p-2">
          <h3 className="px-1 text-[13px] font-semibold">{batchTitle(batch.length)}</h3>
          <QueueList entries={batch} base={base} />
        </section>
      )}
      {rest.length > 0 && <QueueList entries={rest} base={base} />}
    </div>
  );
}

function QueueList({ entries, base }: { entries: QueueEntry[]; base?: string }) {
  return (
    <>
      <QueueTable entries={entries} base={base} />
      <ul className="space-y-3 md:hidden">
        {entries.map((e) => <li key={entryKey(e)}><QueueCard entry={e} base={base} /></li>)}
      </ul>
    </>
  );
}

// Filling says the queue holds back to collect more change requests for a batch.
function Filling({ until }: { until?: string }) {
  if (!until) return null;
  const time = new Date(until).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return <p className="text-[13px] text-muted-fg">{fillingNote(time)}</p>;
}

// Candidate is the commit an entry of a batch is tested on, with its place among the batch.
function Candidate({ e }: { e: QueueEntry }) {
  if (!e.batch_position) return null;
  return (
    <div className="text-xs text-muted-fg">
      {e.batch_position} of {e.batch_size}
      {e.candidate_sha && <> tested on <span className="mono" title={e.candidate_sha}>{shortSHA(e.candidate_sha)}</span></>}
    </div>
  );
}

// An issue has a change request in each repository, so the repository's queue and the number tell entries apart.
const entryKey = (e: QueueEntry) => `${e.issue_key}#${e.change_request_number}`;

function ChangeRequest({ e }: { e: QueueEntry }) {
  if (!e.change_request_url) return <span className="text-muted-fg">#{e.change_request_number}</span>;
  return (
    <a href={e.change_request_url} target="_blank" rel="noreferrer" className="link">
      #{e.change_request_number}<span className="sr-only"> (opens the change request)</span>
    </a>
  );
}

// Doing is what the queue does with an entry or waits on, and since when; an
// entry waiting for the repo's CI lists the checks it waits for.
function Doing({ e, base }: { e: QueueEntry; base?: string }) {
  const checks = e.checks ?? [];
  return (
    <div className="space-y-1.5">
      <div><QueueChip e={e} /></div>
      <div className="text-xs text-muted-fg">{queueAction(e, base)}</div>
      {e.since && (
        <div className="tnum text-xs text-muted-fg">
          {queueSince(e)} <time dateTime={e.since} title={formatWhen(e.since)}>{formatWhen(e.since)}</time> ({ago(e.since)})
        </div>
      )}
      {checks.length > 0 && (
        <div className="space-y-1">
          <div className="text-xs text-muted-fg">{checksSummary(checks)}</div>
          <ul className="flex flex-wrap gap-1">
            {checks.map((c) => (
              <li key={c.name}>
                <Badge tone={checkTone(c.state)} title={`${c.name}: ${c.state}`}>
                  {c.url ? <a href={c.url} target="_blank" rel="noreferrer" className="link">{c.name}</a> : c.name}
                  <span className="sr-only"> {c.state}</span>
                </Badge>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}

// QueueChip is what the queue does with an entry, as a chip; one that needs a
// person carries the waiting dot.
function QueueChip({ e }: { e: QueueEntry }) {
  const b = queueBadge(e);
  return (
    <Badge tone={b.tone}>
      {b.wait && <span aria-hidden="true" className="heartbeat size-[7px] shrink-0 rounded-full bg-current shadow-[0_0_6px_currentColor]" />}
      {b.label}
    </Badge>
  );
}

function Position({ n }: { n: number }): ReactNode {
  return <span className={cn("mono tnum text-[12.5px]", n === 1 ? "font-semibold text-primary" : "text-muted-fg")} title={n === 1 ? "being merged now" : `${n - 1} ahead`}>{n}</span>;
}

function Entry({ e }: { e: QueueEntry }) {
  const note = setNote(e);
  return (
    <span className="flex min-w-0 flex-col gap-y-0.5">
      <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
        <IssueLink issueKey={e.issue_key} />
        <span className="[overflow-wrap:anywhere]">{e.issue_title}</span>
        {e.revert && <Badge tone="warn">revert</Badge>}
      </span>
      {note && <span className="text-xs text-muted-fg">{note}</span>}
    </span>
  );
}

function QueueTable({ entries, base }: { entries: QueueEntry[]; base?: string }) {
  return (
    <Card className="hidden overflow-hidden md:block">
      <Table>
        <TableHeader className="field-label">
          <TableRow className="hover:bg-transparent">
            <TableHead className="w-12">#</TableHead>
            <TableHead>Issue</TableHead>
            <TableHead>Change request</TableHead>
            <TableHead>Doing now</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {entries.map((e) => (
            <TableRow key={entryKey(e)}>
              <TableCell className="align-top"><Position n={e.position} /></TableCell>
              <TableCell className="align-top whitespace-normal"><Entry e={e} /></TableCell>
              <TableCell className="align-top whitespace-nowrap">
                <div className="space-y-1">
                  <ChangeRequest e={e} />
                  {e.head_sha && <div className="mono text-xs text-muted-fg" title={e.head_sha}>{shortSHA(e.head_sha)}</div>}
                  <Candidate e={e} />
                </div>
              </TableCell>
              <TableCell className="align-top whitespace-normal"><Doing e={e} base={base} /></TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Card>
  );
}

// QueueCard is an entry at phone width, where the table does not fit.
function QueueCard({ entry: e, base }: { entry: QueueEntry; base?: string }) {
  return (
    <Card className="space-y-2 px-4 py-3 text-[13px]">
      <div className="flex items-start justify-between gap-2">
        <Entry e={e} />
        <Position n={e.position} />
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
        <ChangeRequest e={e} />
        {e.head_sha && <span className="mono text-muted-fg" title={e.head_sha}>{shortSHA(e.head_sha)}</span>}
      </div>
      <Candidate e={e} />
      <Doing e={e} base={base} />
    </Card>
  );
}
