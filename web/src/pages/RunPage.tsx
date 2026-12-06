import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { SearchXIcon, WorkflowIcon } from "lucide-react";
import { useMemo, type ReactNode } from "react";
import { approvalsQuery, ApiError, issueQuery, projectsQuery, releaseQuery, runPlanQuery, runStepsQuery, verifyRunQuery } from "@/api/queries";
import { useRunEvents } from "@/api/stream";
import { AppLink } from "@/components/app/AppLink";
import { Kicker, KickerLine, useCrumbs, useIssueCrumbs } from "@/components/app/Breadcrumbs";
import { GateDecision } from "@/components/app/decisions";
import { IssueLink } from "@/components/app/IssueLink";
import { useRunSummary } from "@/components/app/project";
import { RunningMark } from "@/components/app/RunningMark";
import { Intervene } from "@/components/app/run-intervene";
import { StepList, StepNotes, stepFacts, useNow } from "@/components/app/run-steps";
import { Transcript } from "@/components/app/run-transcript";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { Stat, Stats } from "@/components/app/Stat";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Card } from "@/components/ui/card";
import { projectCrumb, projectTitle, type Crumb } from "@/crumbs";
import type { RunSummary } from "@/events";
import { shortID, shortSHA } from "@/format";
import { duration } from "@/live";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import { releaseName } from "@/releases";
import { previewCheckName } from "@/runs";
import { runningAgentStep, shownStatus, startupNote, stepName, timeline, totals, usageNote, usd, type Step } from "@/steps";
import { connection, hasRun, releaseRunCrumbs, runCrumbs, selectedStepID, stepEvents, type Connection } from "@/transcript";

const route = getRouteApi("/runs/$id");

// RunPage is one run (M9): its steps on the left, the selected step's
// transcript on the right, live while the run goes.
export function RunPage() {
  const { id } = route.useParams();
  const steps = useQuery(runStepsQuery(id, false));
  // Until the run's status answers (or the read fails) the page does not know
  // whether the run is live.
  const summary = useRunSummary(id);
  if (steps.isPending || (!summary.settled && !steps.error)) return <Crumbs tail={runCrumbs(id, undefined)}><LoadingState rows={6} /></Crumbs>;
  if (steps.error && !steps.data) {
    const missing = steps.error instanceof ApiError && (steps.error.status === 404 || steps.error.status === 400);
    return (
      <Crumbs tail={runCrumbs(id, undefined)}>
        {missing ? (
          <EmptyState level={1} icon={<SearchXIcon className="size-6" />} title="No such run"
            action={<AppLink href="/" className="text-[13px] link">Go to the board</AppLink>}>
            <span className="[overflow-wrap:anywhere]">Frankie has no run <span className="mono">{id}</span>. The link may be mistyped, or from another Frankie.</span>
          </EmptyState>
        ) : (
          <ErrorState level={1} error={steps.error} what="the run" onRetry={() => void steps.refetch()} />
        )}
      </Crumbs>
    );
  }
  return <RunView id={id} run={summary.run} />;
}

function Crumbs({ tail, children }: { tail: Crumb[]; children: ReactNode }) {
  useCrumbs(tail);
  return <>{children}</>;
}

function IssueRunCrumbs({ issueKey, title, tail }: { issueKey: string; title?: string; tail: Crumb[] }) {
  useIssueCrumbs(issueKey, { title, tail });
  return null;
}

function ReleaseRunCrumbs({ releaseID, name, tail }: { releaseID: string; name: string; tail: Crumb[] }) {
  const release = useQuery(releaseQuery(releaseID)).data;
  const project = (useQuery(projectsQuery()).data ?? []).find((p) => p.name === release?.project);
  useCrumbs([...releaseRunCrumbs(project ? { title: projectTitle(project), prefix: project.key_prefix } : undefined, { id: releaseID, name }), ...tail]);
  return null;
}

// PreviewCheckCrumbs: a preview check's run belongs to the project of its
// change request's repository (D158).
function PreviewCheckCrumbs({ repo, tail }: { repo: string; tail: Crumb[] }) {
  const project = (useQuery(projectsQuery()).data ?? []).find((p) => p.name === repo);
  useCrumbs([...(project ? [projectCrumb(project)] : []), ...tail]);
  return null;
}

// VerifyRunCrumbs: the agent run of a Verify run sits under the project's
// Verify page and the Verify run it drove (M20, D252).
function VerifyRunCrumbs({ verifyRunID, tail }: { verifyRunID: string; tail: Crumb[] }) {
  const verify = useQuery(verifyRunQuery(verifyRunID)).data;
  const project = (useQuery(projectsQuery()).data ?? []).find((p) => p.key_prefix === verify?.project);
  useCrumbs([
    ...(project ? [projectCrumb(project), { label: "Verify", href: paths.verify(project.key_prefix) }] : []),
    { label: `Verify run ${shortID(verifyRunID)}`, href: paths.verifyRun(verifyRunID) },
    ...tail,
  ]);
  return null;
}

function PlainCrumbs({ tail }: { tail: Crumb[] }) {
  useCrumbs(tail);
  return null;
}

const connText: Record<Connection, string> = { connecting: "Connecting", live: "Live", reconnecting: "Reconnecting", finished: "Finished" };

function ConnectionChip({ state }: { state: Connection }) {
  return (
    <span role="status" className={cn("flex items-center gap-1.5 text-xs font-medium", state === "live" ? "text-primary" : state === "reconnecting" ? "text-warn" : "text-muted-fg")}>
      {state === "live" ? <RunningMark /> : <span aria-hidden="true" className="size-2 rounded-full bg-current" />}
      {connText[state]}
    </span>
  );
}

// compact writes a token count the way the mock does: 182k.
const compact = (n: number): string => (n >= 10000 ? `${Math.round(n / 1000)}k` : n.toLocaleString("en-US"));

function RunView({ id, run }: { id: string; run: RunSummary | undefined }) {
  const { step: requested } = route.useSearch();
  const stream = useRunEvents(id);
  const conn = connection(run?.Status, stream);
  const live = conn === "live" || conn === "reconnecting";
  const stepsQ = useQuery(runStepsQuery(id, live));
  const plan = useQuery(runPlanQuery(id)).data;
  const steps = useMemo(() => stepsQ.data ?? [], [stepsQ.data]);
  const tl = useMemo(() => timeline(plan ?? [], steps, !live), [plan, steps, live]);
  const runEvents = stream.events.filter((e) => !e.step_run_id).length;
  const selID = selectedStepID(tl, requested, runEvents > 0);
  const index = tl.findIndex((s) => s.id === selID);
  const sel = index >= 0 ? tl[index] : undefined;
  const events = useMemo(() => (selID ? stepEvents(stream.events, selID) : []), [stream.events, selID]);
  const running = live ? runningAgentStep(steps) : undefined;
  const approval = (useQuery(approvalsQuery()).data ?? []).find((a) => sel && a.step_run_id === sel.id);
  const issue = useQuery({ ...issueQuery(run?.IssueKey ?? ""), enabled: !!run?.IssueKey }).data;
  const workflow = issue?.runs.find((r) => r.id === id)?.workflow;
  const now = useNow(live);
  const t = totals(steps);

  const tail = runCrumbs(id, selID ? { id: selID, name: sel ? stepName(sel) : "Run" } : undefined);
  const status = run?.Status ?? stream.end ?? undefined;
  const started = run?.StartedAt ?? run?.CreatedAt;
  const what = run?.VerifyRunID
    ? <>the verifier for <AppLink href={paths.verifyRun(run.VerifyRunID)} className="link">its Verify run</AppLink></>
    : run?.ReleaseID
    ? <>the release agent for <AppLink href={paths.release(run.ReleaseID)} className="link">release {releaseName({ version: run.ReleaseVersion, sha: run.ReleaseSHA ?? "" })}</AppLink></>
    : run?.PreviewCheckID
      ? <>the preview check of {run.PreviewCheckURL
        ? <a href={run.PreviewCheckURL} target="_blank" rel="noreferrer" className="link">{previewCheckName(run)}</a>
        : <span className="mono">{previewCheckName(run)}</span>}{run.PreviewCheckTitle && <> {run.PreviewCheckTitle}</>}</>
      : run?.IssueKey ? <>{workflow ?? "run"} for <IssueLink issueKey={run.IssueKey} title={run.IssueTitle} /></> : null;

  // "Run · review": the step it is on, or the last one it reached.
  const current = (running ?? tl.filter((s) => s.status === "running").at(-1) ?? tl.filter(hasRun).at(-1));
  const position = tl.findIndex((s) => s.id === current?.id) + 1;
  const startedAt = started ? new Date(started) : undefined;
  return (
    <div className="space-y-3.5">
      {run?.VerifyRunID ? <VerifyRunCrumbs verifyRunID={run.VerifyRunID} tail={tail} />
        : run?.ReleaseID ? <ReleaseRunCrumbs releaseID={run.ReleaseID} name={releaseName({ version: run.ReleaseVersion, sha: run.ReleaseSHA ?? "" })} tail={tail} />
        : run?.PreviewCheckID ? <PreviewCheckCrumbs repo={run.PreviewCheckRepo ?? ""} tail={tail} />
        : run?.IssueKey ? <IssueRunCrumbs issueKey={run.IssueKey} title={run.IssueTitle} tail={tail} /> : <PlainCrumbs tail={tail} />}
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2.5">
        <div className="min-w-0 flex-[1_1_280px]">
          {run && (run.VerifyRunID || run.ReleaseID || run.PreviewCheckID || !run.IssueKey) ? (
            // A run that is not an issue's (a Verify run, a release, a preview
            // check) keeps the crumbs as its kicker: they lead back to its page.
            <Kicker />
          ) : (
            <KickerLine>
              run {shortID(id)}
              {run?.IssueKey && <> · <IssueLink issueKey={run.IssueKey} className="!min-h-0 !py-0 text-xs" /></>}
              {workflow && <> · {workflow}</>}
            </KickerLine>
          )}
          <h1 className="display text-[21px] leading-tight sm:text-2xl [overflow-wrap:anywhere]">
            {run?.VerifyRunID ? <>Verify run on {run.VerifyTarget}</> : <>Run{current && <> · {current.step_id}</>}</>}
          </h1>
          {what && !(run?.IssueKey && !run.VerifyRunID && !run.ReleaseID && !run.PreviewCheckID) && <div className="mt-1 text-[13.5px] text-muted-fg [overflow-wrap:anywhere]">{what}</div>}
        </div>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          <ConnectionChip state={conn} />
          {status && <StatusBadge status={status} />}
        </div>
      </div>
      <Stats>
        <Stat label="Cost" value={usd(t.cost)} sub="of this run" />
        <Stat label="Tokens" value={compact(t.input + t.output)} sub={`${t.input.toLocaleString("en-US")} in · ${t.output.toLocaleString("en-US")} out`} />
        <Stat label="Started" value={startedAt ? startedAt.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : "-"}
          sub={started ? `${startedAt!.toLocaleDateString([], { month: "short", day: "numeric" })} · ${duration(started, run?.FinishedAt ?? undefined, now)}` : undefined} />
        <Stat label="Step" tone="primary" value={tl.length > 0 && position > 0 ? `${position} of ${tl.length}` : "-"} sub={current?.step_id} />
      </Stats>
      {tl.length === 0 && runEvents === 0 ? (
        <EmptyState icon={<WorkflowIcon className="size-6" />} title={live ? "No steps yet" : "This run has no steps"}>
          {live ? "The run's first step shows here once it starts, with its transcript beside it." : "The run ended before any step started."}
        </EmptyState>
      ) : (
        <div className="grid items-start gap-3.5 lg:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
          <StepList runID={id} timeline={tl} selected={selID} runEvents={runEvents} className="lg:col-start-2 lg:row-start-1" />
          <Card className="flex min-w-0 flex-col px-[13px] py-3 lg:col-start-1 lg:row-span-2 lg:row-start-1" aria-labelledby="run-transcript-title">
            <SelectedHead step={sel} timeline={tl} index={index} now={now} />
            <Transcript events={events} follow={sel?.status === "running"} empty={emptyText(sel, live)} role={sel?.role} />
            {approval && (
              <div className="mt-3 border-t border-line pt-3">
                <p className="mb-2 text-xs font-medium text-muted-fg [overflow-wrap:anywhere]">This gate waits for a decision: {approval.reason}</p>
                <GateDecision approval={approval} />
              </div>
            )}
          </Card>
          {running && <Intervene key={running.id} step={running} issueKey={run?.IssueKey} className="lg:col-start-2 lg:row-start-2" />}
        </div>
      )}
    </div>
  );
}

function emptyText(s: Step | undefined, live: boolean): string {
  if (!s) return "The run's own events show here.";
  if (s.status === "skipped") return `Skipped: it ${s.skipped_because ?? "did not meet its condition"}.`;
  if (!hasRun(s)) return "This step has not run yet. It starts when the run reaches it.";
  if (s.status === "running" || s.status === "pending") return live ? "No events from this step yet; they show here as they happen." : "This step recorded no events.";
  return "This step recorded no events.";
}

// SelectedHead titles the Transcript plate with the step whose events it shows.
function SelectedHead({ step, timeline, index, now }: { step?: Step; timeline: Step[]; index: number; now: Date }) {
  if (!step) {
    return (
      <div>
        <h2 id="run-transcript-title" className="display text-[15px] leading-5">Transcript</h2>
        <p className="text-xs text-muted-fg">events of the run and its issue, not of a step</p>
      </div>
    );
  }
  const facts = stepFacts(step, now);
  const usage = usageNote(step);
  const startup = startupNote(step);
  const tokens = step.input_tokens + step.output_tokens > 0 ? `${step.input_tokens.toLocaleString()} in · ${step.output_tokens.toLocaleString()} out` : "";
  return (
    <div className="flex flex-wrap items-start justify-between gap-2">
      <div className="min-w-0 flex-1">
        <h2 id="run-transcript-title" className="display text-[15px] leading-5">Transcript</h2>
        <p className="mt-0.5 text-xs text-muted-fg [overflow-wrap:anywhere]">
          <span className="mono font-semibold text-fg">{stepName(step)}</span>
          {" · "}{[facts || step.kind, tokens, step.commit_sha ? `at ${shortSHA(step.commit_sha)}` : ""].filter(Boolean).join(" · ")}
        </p>
        {(usage || startup) && (
          <p className="mono mt-0.5 text-xs text-muted-fg [overflow-wrap:anywhere]">{[usage && `pod used ${usage}`, startup && `pod ${startup}`].filter(Boolean).join(" · ")}</p>
        )}
        <StepNotes timeline={timeline} index={index} />
      </div>
      <StatusBadge status={shownStatus(step)} />
    </div>
  );
}
