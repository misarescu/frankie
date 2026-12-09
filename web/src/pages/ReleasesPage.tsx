import { useQuery } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { RocketIcon } from "lucide-react";
import type { MouseEvent } from "react";
import { approvalsQuery, releasesQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { IssueLink } from "@/components/app/IssueLink";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { Pipeline } from "@/components/app/releases-pipeline";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Alert } from "@/components/ui/alert";
import { Card } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { projectCrumb } from "@/crumbs";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import { shortDay } from "@/dates";
import { formatWhen, shortSHA } from "@/format";
import { otherVersions, pipelineStages, proofsText, releaseGate, releaseTitle, repositoriesText, type ProofCounts, type ReleaseSummary } from "@/releases";

// ReleasesPage lists a project's releases newest first (D130): each one's
// version or commit, status, how far its stages got, its issues and when it
// started and ended. A release held at a human gate reads "waiting for you".
export function ReleasesPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Releases" }]);
  const releases = useQuery(releasesQuery(project.name));
  const gates = useQuery(approvalsQuery()).data ?? [];

  const header = <PageHeader title="Releases" sub={`${project.name} · each release and how far its stages got`} />;
  if (releases.isPending) return <div className="space-y-3.5">{header}<LoadingState rows={4} /></div>;
  if (releases.isError && !releases.data) {
    return <div className="space-y-3.5">{header}<ErrorState error={releases.error} what="the releases" onRetry={() => void releases.refetch()} /></div>;
  }
  const list = releases.data;

  return (
    <div className="space-y-3.5">
      {header}
      {releases.isError && <Alert tone="warn">Could not refresh the releases: {releases.error.message}. Showing what loaded last.</Alert>}
      {list.length === 0 ? (
        <EmptyState icon={<RocketIcon className="size-6" />} title="No releases yet">
          A merge from the merge queue asks for a release when the project declares stages in .factory/config.yaml.
        </EmptyState>
      ) : (
        <>
          <ReleasesTable releases={list} gates={gates} />
          <ul className="space-y-3 md:hidden">
            {list.map((r) => <li key={r.id}><ReleaseCard release={r} gates={gates} /></li>)}
          </ul>
        </>
      )}
    </div>
  );
}

function Name({ r }: { r: ReleaseSummary }) {
  const title = releaseTitle(r);
  return (
    <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
      <AppLink href={paths.release(r.id)} className={cn("link min-w-0 font-semibold [overflow-wrap:anywhere]", title === shortSHA(r.sha) && "mono")}>{title}</AppLink>
      {title !== shortSHA(r.sha) && <span className="mono text-xs text-muted-fg" title={r.sha}>{shortSHA(r.sha)}</span>}
      {r.bump && <span className="text-xs text-muted-fg">{r.bump}</span>}
      {r.version && otherVersions(r).map((v) => <span key={v} className="text-xs text-muted-fg">{v}</span>)}
      {repositoriesText(r) && <span className="text-xs text-muted-fg">{repositoriesText(r)}</span>}
    </span>
  );
}

// Issues links the first few issues of a release, with how many more there are
// and, when a Verify run proved any, how many are verified (D286).
function Issues({ keys, proofs }: { keys: string[]; proofs?: ProofCounts }) {
  if (keys.length === 0) return <span className="text-muted-fg">none</span>;
  const shown = keys.slice(0, 3);
  const proofLine = proofsText({ proofs });
  return (
    <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-0.5">
      {shown.map((k) => <IssueLink key={k} issueKey={k} />)}
      {keys.length > shown.length && <span className="text-muted-fg" title={`${keys.length} issues`}>+{keys.length - shown.length}</span>}
      {proofLine && <span className="text-muted-fg">{proofLine}</span>}
    </span>
  );
}

// ReleaseStatus is the release's status; one held at a human gate reads "waiting for you".
function ReleaseStatus({ r, gated }: { r: ReleaseSummary; gated: boolean }) {
  return gated ? <StatusBadge status="awaiting_human" /> : <StatusBadge status={r.status} />;
}

// Stages is the release's stages as the mock's pipe; the one held at a gate waits for a person.
function Stages({ r, gate }: { r: ReleaseSummary; gate?: { step: string } }) {
  return <Pipeline stages={pipelineStages(r.stages, gate ? [gate.step] : [])} />;
}

const Day = ({ iso }: { iso?: string }) => (iso ? <time dateTime={iso} title={formatWhen(iso)}>{shortDay(iso)}</time> : <span className="text-muted-fg">—</span>);

function ReleasesTable({ releases, gates }: { releases: ReleaseSummary[]; gates: Parameters<typeof releaseGate>[1] }) {
  const router = useRouter();
  // A row opens its release; a link inside it goes where it points.
  const open = (r: ReleaseSummary) => (e: MouseEvent) => {
    if ((e.target as HTMLElement).closest("a")) return;
    void router.navigate({ href: paths.release(r.id) });
  };
  return (
    <Card className="hidden overflow-hidden md:block">
      <Table>
        <TableHeader className="field-label">
          <TableRow className="hover:bg-transparent">
            <TableHead>Release</TableHead>
            <TableHead>Status</TableHead>
            <TableHead>Stages</TableHead>
            <TableHead>Issues</TableHead>
            <TableHead>Created</TableHead>
            <TableHead>Finished</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {releases.map((r) => {
            const gate = releaseGate(r, gates);
            return (
              <TableRow key={r.id} onClick={open(r)} className="cursor-pointer">
                <TableCell><Name r={r} /></TableCell>
                <TableCell><ReleaseStatus r={r} gated={!!gate} /></TableCell>
                <TableCell className="whitespace-normal"><Stages r={r} gate={gate} /></TableCell>
                <TableCell className="whitespace-nowrap"><Issues keys={r.issues} proofs={r.proofs} /></TableCell>
                <TableCell className="tnum whitespace-nowrap"><Day iso={r.created_at} /></TableCell>
                <TableCell className="tnum whitespace-nowrap"><Day iso={r.finished_at} /></TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </Card>
  );
}

// ReleaseCard is a release at phone width, where the table does not fit.
function ReleaseCard({ release: r, gates }: { release: ReleaseSummary; gates: Parameters<typeof releaseGate>[1] }) {
  const gate = releaseGate(r, gates);
  return (
    <Card className="space-y-2 px-4 py-3 text-[13px]">
      <div className="flex items-start justify-between gap-2">
        <Name r={r} />
        <ReleaseStatus r={r} gated={!!gate} />
      </div>
      <Stages r={r} gate={gate} />
      <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs">
        <Issues keys={r.issues} proofs={r.proofs} />
      </div>
      <p className="tnum text-xs text-muted-fg">
        created <Day iso={r.created_at} />{r.finished_at && <>, finished <Day iso={r.finished_at} /></>}
      </p>
    </Card>
  );
}
