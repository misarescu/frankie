import { useQuery } from "@tanstack/react-query";
import { runPlanQuery, runStepsQuery } from "@/api/queries";
import { useRunEvents } from "@/api/stream";
import { AppLink } from "@/components/app/AppLink";
import { IssueLink } from "@/components/app/IssueLink";
import { StepRow, useNow } from "@/components/app/run-steps";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Button } from "@/components/ui/button";
import { Card, CardTitle } from "@/components/ui/card";
import { Rail } from "@/components/ui/progress";
import { label, summary, type RunEvent } from "@/events";
import { shortID } from "@/format";
import { keyPrefix } from "@/issues";
import { clip, keepLatest, LATEST, type LiveRunRef } from "@/live";
import { paths } from "@/paths";
import { isActive, rail } from "@/status";
import { runProgress, shownStatus, timeline, waitNote } from "@/steps";

// useRunProgress reads a run's steps and plan and says how far it is: the page
// header, the Progress figure and the Run plate all follow the same run.
export function useRunProgress(run: Pick<LiveRunRef, "id" | "status"> | undefined, ended = false) {
  const live = !!run && isActive(run.status) && !ended;
  const steps = useQuery({ ...runStepsQuery(run?.id ?? "", live), enabled: !!run });
  const plan = useQuery({ ...runPlanQuery(run?.id ?? ""), enabled: !!run });
  const ran = steps.data ?? [];
  const shown = timeline(plan.data ?? [], ran, !live);
  const progress = runProgress(plan.data ?? [], ran, !live);
  return { steps, plan, ran, shown, progress, current: ran.filter((s) => s.status === "running").at(-1) };
}

// latestActivity is what the agent said and did last, from the run's stream.
const latestActivity = (events: RunEvent[]): RunEvent | undefined => events.reduce<RunEvent[]>((l, e) => keepLatest(l, e, LATEST), []).at(-1);

// LiveRunCard is the Run plate of the issue page (M5.1, D68): the workflow and
// how far the run is, its steps as rows linking to the run page, and the
// agent's latest message from the run's shared stream. It stays live as events
// arrive; the full transcript, steer and abort are on the run page.
export function LiveRunCard({ run, showIssue }: { run: LiveRunRef; showIssue: boolean }) {
  const { events, end, reconnecting } = useRunEvents(run.id);
  const ended = end !== null || !isActive(run.status);
  const { steps, shown, progress: counts, current } = useRunProgress(run, ended);
  const now = useNow(!ended);
  const status = end ?? run.status;
  const latest = latestActivity(events);
  const wait = current && waitNote(current, paths.run(run.id, current.id));
  // The rail moves with the run, not its steps: a gate that failed and looped
  // back leaves the run running.
  const bar = { value: rail(shown.map(shownStatus)).value, state: rail([status]).state };
  return (
    <Card className="px-[13px] py-3" aria-labelledby={`run-${run.id}`}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <CardTitle id={`run-${run.id}`} className="text-[15px]">Run{showIssue && <span className="mono ml-2 text-xs text-muted-fg">{shortID(run.id)}</span>}</CardTitle>
        {ended && <StatusBadge status={status} />}
      </div>
      <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-[13px] text-muted-fg">
        <AppLink href={paths.workflows(keyPrefix(run.issue_key))} className="link inline-block min-h-6 py-0.5 text-fg">{run.workflow}</AppLink>
        {counts.total > 0 && <span><b className="font-semibold text-fg">{counts.done} of {counts.total}</b> steps</span>}
        {showIssue && <IssueLink issueKey={run.issue_key} title={run.issue_title} className="[overflow-wrap:anywhere]" />}
      </div>
      {shown.length > 0 && <Rail value={bar.value} state={bar.state} label={`${counts.done} of ${counts.total} steps finished`} className="mt-2" />}
      <ol aria-label="Steps" className="mt-2.5 grid gap-1.5">
        {shown.length === 0 && (
          <li className="text-[13px] text-muted-fg">
            {steps.isError ? `Could not load its steps: ${steps.error.message}` : ended ? "No steps ran." : "Starting: waiting for the first step."}
          </li>
        )}
        {shown.map((s) => (
          <li key={s.id}>
            <StepRow step={s} now={now} href={s.status === "not started" || s.status === "skipped" ? undefined : paths.run(run.id, s.id)} />
          </li>
        ))}
      </ol>
      {wait && (
        <p className="mt-2 text-xs text-warn">
          {wait.href ? <AppLink href={wait.href} className="link inline-block min-h-6 py-0.5">{wait.text}</AppLink> : wait.text}
        </p>
      )}
      {latest && (
        <>
          <div className="field-label mt-2.5 mb-1">Latest activity</div>
          <p aria-label="Latest activity" className="line-clamp-2 text-[12.5px] text-muted-fg [overflow-wrap:anywhere]">
            <span className="mono font-semibold tracking-[0.04em] text-primary uppercase">{label(latest)}</span>{" "}{clip(summary(latest), 240)}
          </p>
        </>
      )}
      {reconnecting && <p className="mt-2 text-xs text-warn">The live stream dropped; reconnecting.</p>}
      <div className="mt-3 flex flex-wrap gap-2">
        <Button asChild><AppLink href={paths.run(run.id)}>Open run</AppLink></Button>
      </div>
    </Card>
  );
}
