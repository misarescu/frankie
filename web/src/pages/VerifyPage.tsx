import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { CalendarClockIcon, ClipboardCheckIcon, MapIcon, PlayIcon } from "lucide-react";
import { useStartVerifyMap, useStartVerifyRun } from "@/api/mutations";
import { meQuery, verifyQuery, verifyRunsQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { toast } from "@/components/ui/toast";
import { can } from "@/auth";
import { projectCrumb } from "@/crumbs";
import { ago, formatWhen } from "@/format";
import { duration } from "@/live";
import { paths } from "@/paths";
import { scheduleWords, startsWords, canRunNow, findingsWords, isActiveVerify, mapWords, triggerWords, verifyWords, type VerifyMap, type VerifyRun, type VerifyTarget } from "@/verify";
import { usd } from "@/steps";

// VerifyPage is a project's Verify runs (M20, D217, D252): the targets an
// agent drives like a user, each with when it starts and how the last run
// ended, the feature map the agent works from, and every run.
export function VerifyPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Verify" }]);
  const overview = useQuery(verifyQuery(project.key_prefix));
  const runs = useQuery(verifyRunsQuery(project.key_prefix));

  const header = <PageHeader title="Verify" sub="an agent drives each deployed target like a user, saves evidence and files the bugs it finds" />;
  if (overview.isPending) return <div className="space-y-5">{header}<LoadingState rows={4} /></div>;
  if (overview.isError && !overview.data) {
    return <div className="space-y-5">{header}<ErrorState error={overview.error} what="the Verify page" onRetry={() => void overview.refetch()} /></div>;
  }
  const v = overview.data;

  return (
    <div className="space-y-5">
      {header}
      {overview.isError && <Alert tone="warn">Could not refresh the page: {overview.error.message}. Showing what loaded last.</Alert>}
      {v.error && <Alert tone="warn">Could not read the project's configuration: {v.error}. The targets below may be missing.</Alert>}

      <section aria-label="Targets" className="space-y-3">
        <h2 className="display text-[14px]">Targets</h2>
        {v.targets.length === 0 ? (
          <EmptyState icon={<ClipboardCheckIcon className="size-6" />} title="No Verify targets">
            Add a <span className="mono">verify:</span> section with a target to <span className="mono">.factory/config.yaml</span>: a stage or a URL to drive, and when to start (a schedule, after a release, or on demand).
          </EmptyState>
        ) : (
          <ul className="grid gap-3 lg:grid-cols-2">
            {v.targets.map((t) => <li key={t.name} className="min-w-0"><TargetCard target={t} project={project.key_prefix} /></li>)}
          </ul>
        )}
      </section>

      <MapCard map={v.map} maintain={v.maintain_schedule} project={project.key_prefix} hasTargets={v.targets.length > 0} />

      <section aria-label="Runs" className="space-y-3">
        <h2 className="display text-[14px]">Runs</h2>
        {runs.isPending ? <LoadingState rows={3} />
          : runs.isError && !runs.data ? <ErrorState error={runs.error} what="the runs" onRetry={() => void runs.refetch()} />
          : runs.data.length === 0 ? (
            <EmptyState icon={<ClipboardCheckIcon className="size-6" />} title="No Verify runs yet">A run appears here once a target's schedule fires, a release passes its stage, or a person starts one.</EmptyState>
          ) : (
            <>
              <RunsTable runs={runs.data} />
              <ul className="space-y-3 md:hidden">{runs.data.map((r) => <li key={r.id}><RunCard run={r} /></li>)}</ul>
            </>
          )}
      </section>
    </div>
  );
}

// TargetCard is one target: where it points, when it starts, how the last run
// ended and, for a person who may, a button to run it now.
function TargetCard({ target: t, project }: { target: VerifyTarget; project: string }) {
  const me = useQuery(meQuery());
  const start = useStartVerifyRun();
  const navigate = useNavigate();
  const mayRun = can(me.data, project, "verify.run");
  const active = !!t.latest && isActiveVerify(t.latest.status);
  const run = () => start.mutate({ project, target: t.name }, {
    onSuccess: (r) => { toast(`Started a Verify run on ${t.name}.`); void navigate({ to: "/verify-runs/$id", params: { id: r.id } }); },
  });
  return (
    <Card aria-label={t.name} className="h-full">
      <CardHeader>
        <div className="min-w-0">
          <CardTitle className="mono [overflow-wrap:anywhere]">{t.name}</CardTitle>
          <CardDescription className="[overflow-wrap:anywhere]">
            {t.url ? <span className="mono">{t.url}</span> : <>stage <span className="mono">{t.stage}</span></>}
          </CardDescription>
        </div>
        {t.latest ? <StatusBadge status={t.latest.status} label={verifyWords(t.latest.status)} /> : <Badge tone="outline">not run yet</Badge>}
      </CardHeader>
      <CardContent className="space-y-2 text-[13px]">
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1">
          <dt className="text-muted-fg">Starts</dt><dd className="[overflow-wrap:anywhere]">{startsWords(t)}</dd>
          {t.schedule && (
            <>
              <dt className="text-muted-fg">Next run</dt>
              <dd className="tnum">{t.next_run_at ? <time dateTime={t.next_run_at} title={`${scheduleWords(t.schedule)}`}>{formatWhen(t.next_run_at)}</time> : <span className="text-muted-fg">never</span>}</dd>
            </>
          )}
          <dt className="text-muted-fg">Budget</dt><dd className="tnum">{usd(t.budget_usd)} per run</dd>
          <dt className="text-muted-fg">Latest</dt>
          <dd>
            {t.latest ? (
              <AppLink href={paths.verifyRun(t.latest.id)} className="text-primary hover:underline">
                {isActiveVerify(t.latest.status) ? (t.latest.status === "queued" ? "waiting to start" : "running now") : `${findingsWords(t.latest.findings)}, ${t.latest.finished_at ? ago(t.latest.finished_at) : ""}`.replace(/, $/, "")}
              </AppLink>
            ) : <span className="text-muted-fg">no run yet</span>}
          </dd>
        </dl>
        {t.on_demand && mayRun && (
          <div>
            <Button size="sm" variant="outline" disabled={start.isPending || !canRunNow(t)} onClick={run}>
              <PlayIcon className="size-3.5" />{start.isPending ? "Starting…" : active ? "A run is going" : "Run now"}
            </Button>
            <WriteError error={start.error} what="start the run" className="mt-1" />
          </div>
        )}
        {!t.on_demand && <p className="text-xs text-muted-fg">Runs only when its schedule or a release starts it.</p>}
      </CardContent>
    </Card>
  );
}

// MapCard is the feature map the verifier works from (D251): what it holds,
// when it is checked against the code and, with none, how one comes to be.
function MapCard({ map, maintain, project, hasTargets }: { map: VerifyMap; maintain: string; project: string; hasTargets: boolean }) {
  const me = useQuery(meQuery());
  const ask = useStartVerifyMap();
  const mayRun = can(me.data, project, "verify.run");
  const kind = map.present ? "maintain" : "map";
  const label = map.present ? "Update the feature map" : "Write the feature map";
  const go = () => ask.mutate({ project, kind }, { onSuccess: (r) => toast(`Started ${r.key}: an agent ${map.present ? "updates" : "writes"} the feature map.`) });
  const started = ask.data;
  const button = (
    <Button size="sm" variant="outline" disabled={ask.isPending || !hasTargets || !!started} onClick={go}>
      {ask.isPending ? "Starting…" : label}
    </Button>
  );
  const action = mayRun && (
    <div className="space-y-1">
      {hasTargets ? button : (
        <Tooltip>
          <TooltipTrigger asChild><span tabIndex={0} className="inline-block">{button}</span></TooltipTrigger>
          <TooltipContent>Add a Verify target to .factory/config.yaml first: the map is proved against one.</TooltipContent>
        </Tooltip>
      )}
      {started && <p className="text-xs">Started <AppLink href={paths.issue(started.key)} className="mono text-primary hover:underline">{started.key}</AppLink>; its change request waits for a person to approve it.</p>}
      <WriteError error={ask.error} what="start the feature map issue" />
    </div>
  );
  return (
    <Card role="region" aria-label="Feature map">
      <CardHeader>
        <div>
          <CardTitle>Feature map</CardTitle>
          <CardDescription>what the verifier knows to try: each feature and its journeys, in <span className="mono">.factory/verify/</span></CardDescription>
        </div>
        <Badge tone={map.present ? "ok" : "neutral"}>{map.present ? "present" : "absent"}</Badge>
      </CardHeader>
      <CardContent className="space-y-3 text-[13px]">
        {map.present ? (
          <>
            <p className="flex items-center gap-2"><MapIcon className="size-4 shrink-0 text-muted-fg" />{mapWords(map)}</p>
            <p className="flex items-center gap-2 text-muted-fg">
              <CalendarClockIcon className="size-4 shrink-0" />
              {maintain ? `Checked against the code ${scheduleWords(maintain)}.` : "Not checked against the code on a schedule."}
            </p>
            {action}
          </>
        ) : (
          <>
            <p className="max-w-[75ch]">
              There is no feature map yet, so a Verify run has nothing to follow. The <span className="mono">verify-map</span> workflow writes one: an agent reads the code, describes each feature and its journeys, proves one journey against a target and opens a change request for a person to review.
            </p>
            {action}
          </>
        )}
      </CardContent>
    </Card>
  );
}

const th = "px-2 py-2 font-medium whitespace-nowrap";

function RunsTable({ runs }: { runs: VerifyRun[] }) {
  return (
    <Card className="hidden overflow-hidden md:block">
      <Table>
        <TableHeader className="text-xs2 uppercase tracking-wider">
          <TableRow className="hover:bg-transparent">
            <TableHead>Status</TableHead><TableHead>Target</TableHead><TableHead>Started</TableHead><TableHead>Findings</TableHead>
            <TableHead className={th}>Duration</TableHead><TableHead className="text-right">Cost</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {runs.map((r) => (
            <TableRow key={r.id}>
              <TableCell><StatusBadge status={r.status} label={verifyWords(r.status)} /></TableCell>
              <TableCell className="whitespace-normal">
                <AppLink href={paths.verifyRun(r.id)} className="mono font-medium text-primary hover:underline">{r.target}</AppLink>
                <div className="text-xs text-muted-fg">{triggerWords(r)}</div>
              </TableCell>
              <TableCell className="tnum whitespace-nowrap text-muted-fg" title={formatWhen(r.started_at ?? r.created_at)}>{ago(r.started_at ?? r.created_at)}</TableCell>
              <TableCell className="tnum">{isActiveVerify(r.status) ? <span className="text-muted-fg">-</span> : r.findings}</TableCell>
              <TableCell className="tnum whitespace-nowrap">{r.started_at ? duration(r.started_at, r.finished_at, new Date()) : <span className="text-muted-fg">-</span>}</TableCell>
              <TableCell className="tnum text-right">{usd(r.cost_usd)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Card>
  );
}

// RunCard is a run at phone width, where the table does not fit.
function RunCard({ run: r }: { run: VerifyRun }) {
  return (
    <Card className="space-y-1.5 px-4 py-3 text-[13px]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <AppLink href={paths.verifyRun(r.id)} className="mono font-medium text-primary hover:underline [overflow-wrap:anywhere]">{r.target}</AppLink>
        <StatusBadge status={r.status} label={verifyWords(r.status)} />
      </div>
      <p className="text-xs text-muted-fg">{triggerWords(r)} · <time dateTime={r.started_at ?? r.created_at} title={formatWhen(r.started_at ?? r.created_at)}>{ago(r.started_at ?? r.created_at)}</time></p>
      <p className="tnum text-xs text-muted-fg">
        {isActiveVerify(r.status) ? "in progress" : findingsWords(r.findings)}
        {r.started_at && <> · {duration(r.started_at, r.finished_at, new Date())}</>} · {usd(r.cost_usd)}
      </p>
    </Card>
  );
}
