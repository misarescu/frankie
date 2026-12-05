import { RepeatIcon } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { AppLink } from "@/components/app/AppLink";
import { RunningMark } from "@/components/app/RunningMark";
import { Card, CardDescription, CardTitle } from "@/components/ui/card";
import { duration } from "@/live";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import { statusLabel, statusTone } from "@/status";
import { shownStatus, stepName, usd, waitNote, who, type Step } from "@/steps";
import { loopBack, RUN_SECTION } from "@/transcript";

// useNow is the time, ticking every second while active, so a running
// step's duration counts up.
export function useNow(active: boolean): Date {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    if (!active) return;
    const t = setInterval(() => setNow(new Date()), 1000);
    return () => clearInterval(t);
  }, [active]);
  return now;
}

const marker: Record<string, string> = { ok: "bg-ok", bad: "bg-bad", primary: "bg-primary", warn: "bg-warn" };

// StepMark is a step's state as the mock's diamond (.stp .ic): green when it
// succeeded, red when it failed, the turning mark while it runs, grey when it
// has not run.
export function StepMark({ status, className }: { status: string; className?: string }) {
  if (status === "running") return <RunningMark className={cn("size-[19px]", className)} />;
  return (
    <span aria-hidden="true" className={cn("grid size-[19px] shrink-0 place-items-center", className)}>
      <i className={cn("block size-2.5 rotate-45", marker[statusTone(status)] ?? "bg-edge")} />
    </span>
  );
}

// stepFacts is what the step list and the transcript's header say about a
// step: who does it, how long it took and what it cost.
export function stepFacts(s: Step, now: Date): string {
  return [who(s), duration(s.started_at, s.finished_at, now), s.cost_usd > 0 ? usd(s.cost_usd) : ""].filter(Boolean).join(" · ");
}

// stepTime is the mock's right-hand text of a step row: how long it took and
// what it cost, "running" with its time while it runs, or why it has not.
export function stepTime(s: Step, now: Date, unrun = "waiting"): string {
  if (s.status === "not started") return unrun;
  if (s.status === "skipped") return "skipped";
  if (!s.started_at) return statusLabel(shownStatus(s));
  const time = duration(s.started_at, s.finished_at, now);
  if (s.status === "running" || s.status === "pending") return `${statusLabel(shownStatus(s))} · ${time}`;
  return [time, s.cost_usd > 0 ? usd(s.cost_usd) : ""].filter(Boolean).join(" · ");
}

// StepRow is one step as the mock's .stp row: a diamond, its name, and its
// time and cost on the right. It links when href is given. notes go under the
// name; the running step carries the scanning light.
export function StepRow({ step, now, href, selected, unrun, detail, notes }: {
  step: Step; now: Date; href?: string; selected?: boolean; unrun?: string; detail?: ReactNode; notes?: ReactNode;
}) {
  const status = shownStatus(step);
  const idle = step.status === "not started" || step.status === "skipped";
  const running = step.status === "running";
  const cls = cn(
    "relative flex w-full items-center gap-2.5 bg-card px-2.5 py-[7px] text-left text-[13.5px] outline-1 -outline-offset-1 outline-line",
    running && "step-scan outline-primary", selected && "outline-primary bg-primary-soft", idle && !selected && "text-muted-fg",
    href && "hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
  );
  const title = [stepName(step), statusLabel(status), who(step), step.skipped_because].filter(Boolean).join(" · ");
  const body = (
    <>
      <StepMark status={status} />
      <span className="min-w-0 flex-1">
        <span className="block [overflow-wrap:anywhere]">{stepName(step)}</span>
        {detail && <span className="block text-xs text-muted-fg [overflow-wrap:anywhere]">{detail}</span>}
        {notes}
      </span>
      <span className="mono ml-auto shrink-0 text-xs font-medium whitespace-nowrap text-muted-fg">{stepTime(step, now, unrun)}</span>
      <span className="sr-only">{statusLabel(status)}</span>
    </>
  );
  if (!href) return <div className={cls} title={title}>{body}</div>;
  return <AppLink href={href} aria-current={selected ? "true" : undefined} className={cls} title={title}>{body}</AppLink>;
}

// StepNotes are the lines under a step: why it ran again, why it was
// skipped, and what it waits for.
export function StepNotes({ timeline, index, link = true }: { timeline: Step[]; index: number; link?: boolean }) {
  const s = timeline[index]!;
  const loop = loopBack(timeline, index);
  const wait = waitNote(s);
  return (
    <>
      {loop && (
        <span className="mt-1 flex items-center gap-1 text-xs text-bad">
          <RepeatIcon aria-hidden="true" className="size-3 shrink-0" />{loop}
        </span>
      )}
      {s.status === "skipped" && s.skipped_because && <span className="block text-xs text-muted-fg">skipped: {s.skipped_because}</span>}
      {wait && (
        <span className="block text-xs text-warn">
          {wait.href && link ? <AppLink href={wait.href} className="underline underline-offset-2">{wait.text}</AppLink> : wait.text}
        </span>
      )}
    </>
  );
}

// StepList is the run's steps (D73, D98) as rows that select one: what ran, in
// order, the skipped steps where they would have run, and, while the run
// goes, the steps not reached yet, greyed.
export function StepList({ runID, timeline, selected, runEvents, className }: { runID: string; timeline: Step[]; selected?: string; runEvents: number; className?: string }) {
  const now = useNow(timeline.some((s) => s.status === "running"));
  return (
    <Card className={cn("h-fit px-[13px] py-3", className)} aria-labelledby="run-steps-title">
      <CardTitle id="run-steps-title" className="text-[15px]">Steps</CardTitle>
      <CardDescription className="mt-1">The workflow snapshotted at start.</CardDescription>
      <ol className="mt-2.5 grid gap-1.5">
        {runEvents > 0 && (
          <li>
            <AppLink href={paths.run(runID, RUN_SECTION)} aria-current={selected === RUN_SECTION ? "true" : undefined}
              className={cn("relative flex w-full items-center gap-2.5 bg-card px-2.5 py-[7px] text-left text-[13.5px] outline-1 -outline-offset-1 outline-line hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
                selected === RUN_SECTION && "bg-primary-soft outline-primary")}>
              <span aria-hidden="true" className="grid size-[19px] shrink-0 place-items-center"><i className="block size-2.5 rotate-45 bg-edge" /></span>
              <span className="min-w-0 flex-1">
                <span className="block">Run</span>
                <span className="block text-xs text-muted-fg">events of the run and its issue</span>
              </span>
              <span className="mono ml-auto shrink-0 text-xs font-medium text-muted-fg">{runEvents} {runEvents === 1 ? "event" : "events"}</span>
            </AppLink>
          </li>
        )}
        {timeline.map((s, i) => (
          <li key={s.id}>
            <StepRow step={s} now={now} href={paths.run(runID, s.id)} selected={s.id === selected} unrun="not reached yet"
              detail={who(s) || undefined} notes={<StepNotes timeline={timeline} index={i} link={false} />} />
          </li>
        ))}
      </ol>
    </Card>
  );
}
