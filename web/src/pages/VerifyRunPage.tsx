import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { ClipboardXIcon } from "lucide-react";
import { useEffect } from "react";
import { ApiError, projectsQuery, verifyRunQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { RunningMark } from "@/components/app/RunningMark";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { StatusBadge } from "@/components/app/StatusBadge";
import { EvidenceGallery } from "@/components/app/verify-evidence";
import { Proofs } from "@/components/app/verify-proof";
import { Findings, Journeys, UncoveredList } from "@/components/app/verify-report";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { projectCrumb } from "@/crumbs";
import { ago, formatWhen, shortID } from "@/format";
import { duration } from "@/live";
import { paths } from "@/paths";
import { usd } from "@/steps";
import { isActiveVerify, journeyCounts, plural, triggerWords, verifyWords, type VerifyRunDetail } from "@/verify";

const route = getRouteApi("/verify-runs/$id");

// VerifyRunPage is one Verify run (M20, D252): how it ended, the journeys the
// verifier walked, the findings it filed with their evidence, everything it
// saved and what it could not cover. It follows the run while it goes.
export function VerifyRunPage() {
  const { id } = route.useParams();
  const run = useQuery(verifyRunQuery(id));
  const projects = useQuery(projectsQuery()).data ?? [];
  const project = projects.find((p) => p.key_prefix === run.data?.project);
  useCrumbs([...(project ? [projectCrumb(project), { label: "Verify", href: paths.verify(project.key_prefix) }] : []), { label: `Verify run ${shortID(id)}` }]);

  if (run.isPending) return <LoadingState rows={5} />;
  if (run.isError && !run.data) {
    if (run.error instanceof ApiError && (run.error.status === 404 || run.error.status === 400)) {
      return (
        <EmptyState level={1} icon={<ClipboardXIcon className="size-6" />} title="No such Verify run"
          action={project && <Button asChild variant="outline" size="sm"><AppLink href={paths.verify(project.key_prefix)}>Open the Verify page</AppLink></Button>}>
          No Verify run has the id <span className="mono [overflow-wrap:anywhere]">{id}</span>.
        </EmptyState>
      );
    }
    return <ErrorState level={1} error={run.error} what="the Verify run" onRetry={() => void run.refetch()} />;
  }
  return <VerifyRun run={run.data} stale={run.isError ? run.error.message : undefined} />;
}

function VerifyRun({ run, stale }: { run: VerifyRunDetail; stale?: string }) {
  const active = isActiveVerify(run.status);
  const report = run.report;
  const counts = journeyCounts(report);
  const started = run.started_at ?? run.created_at;

  // A URL fragment (#evidence-<id>) names a piece of evidence: scroll to it once the gallery is there.
  const hash = typeof window === "undefined" ? "" : window.location.hash;
  const evidenceCount = run.evidence.length;
  useEffect(() => {
    if (hash.startsWith("#evidence-")) document.getElementById(hash.slice(1))?.scrollIntoView({ block: "center" });
  }, [hash, evidenceCount]);

  return (
    <div className="space-y-3.5">
      <PageHeader
        title={<>Verify run on <span className="mono">{run.target}</span><StatusBadge status={run.status} label={verifyWords(run.status)} className="ml-1 tracking-normal" /></>}
        sub={
          <span className="[overflow-wrap:anywhere]">
            {triggerWords(run)}
            {run.release && <> · <AppLink href={paths.release(run.release.id)} className="link">release {run.release.version || run.release.sha.slice(0, 7)}</AppLink></>}
            {" · "}{active ? "started" : "ran"} {formatWhen(started)}{" · "}{duration(started, run.finished_at, new Date())}
          </span>
        }
        actions={
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-[13px]">
            {active && <span role="status" className="flex items-center gap-1.5 text-xs font-medium text-primary"><RunningMark />Live</span>}
            <span className="tnum"><span className="text-muted-fg">Cost </span><span className="font-medium">{usd(run.cost_usd)}</span><span className="text-muted-fg"> of {usd(run.budget_usd)}</span></span>
            {run.run_id && <AppLink href={paths.run(run.run_id)} className="link">Agent run transcript</AppLink>}
          </div>
        }
      />
      {stale && <Alert tone="warn">Could not refresh the run: {stale}. Showing what loaded last.</Alert>}

      <Card>
        <CardContent className="space-y-1 text-[13px]">
          {active ? (
            <p className="flex items-center gap-2"><RunningMark />{run.status === "queued" ? "Waiting for the verifier to start." : "The verifier is working. Findings and evidence appear here as it saves them."}</p>
          ) : (
            <p className="max-w-[75ch] [overflow-wrap:anywhere]">{run.summary || report?.summary || "The run left no summary."}</p>
          )}
          {report && (
            <p className="text-xs text-muted-fg">
              {plural(report.journeys.length, "journey")}: {counts.passed} passed, {counts.failed} failed, {counts.inconclusive} inconclusive
              {" · "}{plural(run.findings.length, "finding")}{" · "}{plural(run.evidence.length, "file")} of evidence
              {run.map_sha && <> · feature map at <span className="mono">{run.map_sha.slice(0, 7)}</span></>}
              {run.finished_at && <> · finished {ago(run.finished_at)}</>}
            </p>
          )}
        </CardContent>
      </Card>

      {run.status === "error" && !report && (
        <Alert tone="bad">Frankie could not run this one: {run.summary || "no reason was recorded"}. Nothing was verified; the agent run's transcript may say more.</Alert>
      )}
      {report && report.journeys.length > 0 && <Journeys journeys={report.journeys} />}
      <Proofs changes={run.changes ?? []} runID={run.id} />
      {(run.findings.length > 0 || (report?.findings.length ?? 0) > 0) && <Findings report={report} rows={run.findings} evidence={run.evidence} />}
      {report && report.uncovered.length > 0 && <UncoveredList uncovered={report.uncovered} />}
      {run.evidence.length > 0 && (
        <section aria-label="Evidence" className="space-y-3">
          <h2 className="display text-[14px]">Evidence <span className="tnum text-xs font-normal text-muted-fg">{run.evidence.length}</span></h2>
          <EvidenceGallery evidence={run.evidence} />
        </section>
      )}
      {!active && !report && run.status !== "error" && run.evidence.length === 0 && (
        <EmptyState title="The run has no report">It ended without a verify report, so there are no journeys or findings to show.</EmptyState>
      )}
    </div>
  );
}
