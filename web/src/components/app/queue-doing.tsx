import { RunningMark } from "@/components/app/RunningMark";
import { Card } from "@/components/ui/card";
import { Rail } from "@/components/ui/progress";
import { cn } from "@/lib/utils";
import { shortSHA } from "@/format";
import type { Doing, DoingStep } from "@/mergequeue";

const diamond: Record<Exclude<DoingStep["state"], "run">, string> = { ok: "bg-ok", idle: "bg-edge", bad: "bg-bad" };

// QueueDoing is the panel above the queue (D225): what the queue does now, a
// step per stage of the entry it works on, or per candidate of the batch it
// tests, with a rail of how far it got.
export function QueueDoing({ doing, base }: { doing: Doing; base?: string }) {
  return (
    <Card className="space-y-2.5 px-3.5 py-3" role="region" aria-label="Doing now">
      <h2 className="display text-[15px] [overflow-wrap:anywhere]">Doing now · {doing.title}</h2>
      <ol className="grid gap-1.5">
        {doing.steps.map((s) => (
          <li
            key={s.label}
            aria-current={s.state === "run" ? "step" : undefined}
            className={cn("flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-0.5 bg-card px-2.5 py-1.5 outline-1 -outline-offset-1 outline-line", s.state === "run" && "step-scan outline-primary")}
          >
            {s.state === "run"
              ? <RunningMark />
              : <span aria-hidden="true" className="grid size-4 shrink-0 place-items-center"><i className={cn("block size-2.5 rotate-45", diamond[s.state])} /></span>}
            <span className="min-w-0 flex-1 truncate text-[13px]">{s.label}</span>
            <span className="sr-only">: {s.state === "ok" ? "done" : s.state === "run" ? "now" : s.state === "bad" ? "failed" : "waiting"}</span>
            {s.detail && <span className="mono min-w-0 truncate pl-6.5 text-xs text-muted-fg max-sm:basis-full sm:ml-auto sm:max-w-[55%] sm:pl-0" title={s.detail}>{s.detail}</span>}
          </li>
        ))}
      </ol>
      <Rail value={doing.value} state="running" label={`${doing.value} percent through`} />
      {(doing.sha || base) && (
        <p className="flex flex-wrap gap-x-3.5 text-[12.5px] text-muted-fg">
          {doing.sha && <span>tested on <b className="mono font-semibold text-fg" title={doing.sha}>{shortSHA(doing.sha)}</b></span>}
          {base && <span>into <b className="font-semibold text-fg">{base}</b></span>}
        </p>
      )}
    </Card>
  );
}
