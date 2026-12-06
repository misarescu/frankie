import { useQuery } from "@tanstack/react-query";
import { useRef, useState, type UIEvent } from "react";
import { AppLink } from "@/components/app/AppLink";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuLabel, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Rail } from "@/components/ui/progress";
import { mergeQueueQuery, runPlanQuery, runStepsQuery } from "@/api/queries";
import { boardLanes, cardActivity, laneSelectable, laneWhyNot, queueBatch, releaseVersion, type Lane } from "@/board";
import type { ReleaseSummary } from "@/releases";
import type { IssueSummary } from "@/issues";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";

// Every type an issue can carry (D214); the filter lists the ones the board has.
const TYPES = ["issue", "epic", "story", "task", "bug"] as const;

// BoardLanes is the board's default view (D225): its leaves in four lanes,
// Ready, Running, In queue and Merged, searched and filtered by type. A
// person selects cards in the first two to run or stop them. At phone width a
// lane fills the screen, the others a swipe away, with a chip per lane above.
export function BoardLanes({ project, issues, releases, runnable, pending, onRun, onStop }: {
  project: string;
  issues: IssueSummary[];
  releases?: ReleaseSummary[];
  runnable: boolean;
  pending: boolean;
  // done is called once the issues were started or stopped, to clear them.
  onRun: (keys: string[], done: () => void) => void;
  onStop: (keys: string[], done: () => void) => void;
}) {
  const [query, setQuery] = useState("");
  const [types, setTypes] = useState<ReadonlySet<string>>(new Set());
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [current, setCurrent] = useState(0);
  const cols = useRef<HTMLDivElement>(null);
  const lanes = boardLanes(issues, { query, types });
  const queued = lanes.some((l) => l.id === "queue" && l.issues.length > 0);
  const queue = useQuery({ ...mergeQueueQuery(project), enabled: queued });
  const batchOf = (key: string) => queueBatch([...(queue.data?.entries ?? []), ...(queue.data?.queues?.flatMap((q) => q.entries) ?? [])].find((e) => e.issue_key === key));

  const pick = (lane: Lane): string[] => lane.issues.filter((i) => laneSelectable(lane, i) && selected.has(i.key)).map((i) => i.key);
  const toggle = (keys: string[], on: boolean) => setSelected((s) => {
    const next = new Set(s);
    for (const k of keys) if (on) next.add(k); else next.delete(k);
    return next;
  });
  const act = (lane: Lane) => {
    const keys = pick(lane);
    if (keys.length === 0) return;
    const done = () => toggle(keys, false);
    if (lane.action === "run") onRun(keys, done);
    else onStop(keys, done);
  };
  const jump = (n: number) => {
    const el = cols.current?.children[n] as HTMLElement | undefined;
    if (!el || !cols.current) return;
    const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    cols.current.scrollTo({ left: el.offsetLeft - cols.current.offsetLeft, behavior: reduce ? "auto" : "smooth" });
  };
  // The chip of the lane in view follows a swipe.
  const onScroll = (e: UIEvent<HTMLDivElement>) => {
    const box = e.currentTarget;
    let best = 0;
    let d = Infinity;
    Array.from(box.children).forEach((c, n) => {
      const dd = Math.abs((c as HTMLElement).offsetLeft - box.offsetLeft - box.scrollLeft);
      if (dd < d) { d = dd; best = n; }
    });
    setCurrent(best);
  };

  return (
    <div className="space-y-3">
      <div className="flex items-end gap-2">
        <label className="block max-w-[360px] min-w-0 flex-1 space-y-1">
          <span className="block field-label">Search issues</span>
          <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Key, title or label" />
        </label>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="outline" className="shrink-0">Filter{types.size > 0 ? ` (${types.size})` : ""}</Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start">
            <DropdownMenuLabel>Issue types</DropdownMenuLabel>
            {TYPES.filter((t) => types.has(t) || issues.some((i) => i.type === t)).map((t) => (
              <DropdownMenuCheckboxItem
                key={t}
                checked={types.has(t)}
                onSelect={(e) => e.preventDefault()}
                onCheckedChange={(on) => setTypes((s) => { const n = new Set(s); if (on) n.add(t); else n.delete(t); return n; })}
              >
                {t[0]!.toUpperCase() + t.slice(1)}
              </DropdownMenuCheckboxItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <div role="group" aria-label="Jump to lane" className="scroll-thin -mx-4 flex gap-1.5 overflow-x-auto px-4 pb-0.5 md:hidden">
        {lanes.map((l, n) => (
          <button
            key={l.id}
            type="button"
            aria-current={current === n ? "true" : undefined}
            onClick={() => jump(n)}
            className={cn(
              "mono inline-flex min-h-11 shrink-0 cursor-pointer items-center gap-1.5 px-3 text-[11.5px] font-semibold tracking-[0.05em] uppercase outline-1 -outline-offset-1 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
              current === n ? "bg-primary-soft text-primary outline-primary" : "text-fg outline-edge",
            )}
          >
            {l.title}<span className={cn("font-medium", current === n ? "text-primary" : "text-muted-fg")}>{l.issues.length + l.more}</span>
          </button>
        ))}
      </div>
      <div
        ref={cols}
        tabIndex={0}
        role="region"
        aria-label="Board lanes"
        onScroll={onScroll}
        className="scroll-thin grid auto-cols-[86%] grid-flow-col gap-3 overflow-x-auto overscroll-x-contain pb-1.5 max-md:snap-x max-md:snap-mandatory md:auto-cols-[minmax(240px,1fr)]"
      >
        {lanes.map((lane) => {
          const selectable = runnable && lane.action ? lane.issues.filter((i) => laneSelectable(lane, i)) : [];
          const chosen = pick(lane);
          const all = selectable.length > 0 && chosen.length === selectable.length;
          return (
            <section key={lane.id} aria-label={lane.title} className="min-w-0 snap-start">
              <div className="mb-2.5 flex min-h-9 flex-wrap items-center gap-x-2 gap-y-1.5">
                {selectable.length > 0 && (
                  <Checkbox
                    aria-label={`Select all in ${lane.title}`}
                    checked={all ? true : chosen.length > 0 ? "indeterminate" : false}
                    onCheckedChange={(v) => toggle(selectable.map((i) => i.key), v === true)}
                  />
                )}
                <h2 className="display flex flex-1 items-baseline gap-2 text-base whitespace-nowrap">
                  {lane.title}<span className="mono text-xs font-medium text-muted-fg">{lane.issues.length + lane.more}</span>
                </h2>
                {runnable && lane.action === "run" && (
                  <Button size="sm" disabled={chosen.length === 0 || pending} onClick={() => act(lane)}>
                    Run ({chosen.length})
                  </Button>
                )}
                {runnable && lane.action === "stop" && (
                  <Button size="sm" variant="destructive" disabled={chosen.length === 0 || pending} onClick={() => act(lane)}>
                    Stop ({chosen.length})
                  </Button>
                )}
              </div>
              <div className="space-y-2">
                {lane.issues.map((i) => (
                  <LaneCard
                    key={i.key}
                    issue={i}
                    lane={lane}
                    selectable={runnable && laneSelectable(lane, i)}
                    whyNot={laneWhyNot(lane, i)}
                    badge={lane.id === "queue" ? batchOf(i.key) : lane.id === "merged" ? releaseVersion(i.key, releases) : undefined}
                    selected={selected.has(i.key)}
                    onSelect={(on) => toggle([i.key], on)}
                  />
                ))}
                {lane.issues.length === 0 && <p className="px-1 text-xs text-muted-fg">{query || types.size ? "Nothing here matches." : "Nothing here."}</p>}
                {lane.more > 0 && (
                  <AppLink href={paths.board(project, { view: "list", finished: 1 })} className="block px-1 text-xs link">
                    {lane.more} more in the list
                  </AppLink>
                )}
              </div>
            </section>
          );
        })}
      </div>
    </div>
  );
}

function LaneCard({ issue: i, lane, selectable, whyNot, badge, selected, onSelect }: {
  issue: IssueSummary;
  lane: Lane;
  selectable: boolean;
  // Why a card of a lane with an action cannot be selected: its checkbox shows disabled.
  whyNot?: string;
  // What the badge reads in place of the status: a batch position, a version.
  badge?: string;
  selected: boolean;
  onSelect: (on: boolean) => void;
}) {
  const runId = i.latest_run?.id ?? "";
  const live = lane.id === "running" && runId !== "";
  const steps = useQuery({ ...runStepsQuery(runId, true), enabled: live });
  const plan = useQuery({ ...runPlanQuery(runId), enabled: live });
  const act = live && steps.data && plan.data ? cardActivity(plan.data, steps.data) : undefined;
  const label = i.status === "running" ? act?.current?.replaceAll("-", " ").replaceAll("_", " ") ?? badge : badge;
  const merged = lane.id === "merged";
  const body = (
    <div className="min-w-0">
      <div className="mono text-xs text-muted-fg">{i.key}</div>
      <div className="mt-0.5 mb-1.5 line-clamp-2 text-[13.5px] font-semibold [overflow-wrap:anywhere]"><AppLink href={paths.issue(i.key)} className="link-quiet">{i.title}</AppLink></div>
      <div className="flex flex-wrap items-center gap-1.5">
        <StatusBadge status={i.status} label={label} />
        {i.stopped_at && <span className="bg-muted px-1.5 text-xs2 text-muted-fg" title="a person stopped it; it waits until someone starts it again">stopped</span>}
        {i.start_requested_at && lane.id === "ready" && <span className="bg-muted px-1.5 text-xs2 text-muted-fg" title="someone asked to start it">requested</span>}
      </div>
      {(lane.id === "running" || merged) && (
        <Rail
          className="mt-2"
          value={merged ? 100 : act && act.total > 0 ? (100 * act.done) / act.total : 0}
          state={merged ? "done" : i.status === "awaiting_human" || i.status === "running" ? "running" : "idle"}
          label={merged ? (i.status === "done" ? "Done" : "Merged") : act && act.total > 0 ? `Run ${act.done} of ${act.total} steps` : "Run in progress"}
        />
      )}
    </div>
  );
  const frame = "bg-card px-2.5 py-[9px] outline-1 -outline-offset-1 outline-line";
  if (!selectable && !whyNot) return <div className={frame}>{body}</div>;
  return (
    <div className={cn("grid grid-cols-[auto_minmax(0,1fr)] items-start gap-2.5", frame, selected && "outline-2 -outline-offset-2 outline-primary")}>
      <Checkbox
        aria-label={`Select ${i.key} to ${lane.action === "run" ? "run" : "stop"}`}
        title={selectable ? undefined : whyNot}
        disabled={!selectable}
        checked={selected}
        onCheckedChange={(v) => onSelect(v === true)}
      />
      {body}
    </div>
  );
}
