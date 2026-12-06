import { useQuery } from "@tanstack/react-query";
import { ChevronRightIcon } from "lucide-react";
import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { questionsQuery } from "@/api/queries";
import { QuestionAnswer } from "@/components/app/decisions";
import { IssueLink } from "@/components/app/IssueLink";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { label, summary, type RunEvent } from "@/events";
import { cn } from "@/lib/utils";
import { atBottom, diffLine, isError, isShell, rows, type Row } from "@/transcript";

const str = (v: unknown): string => (v === undefined || v === null ? "" : typeof v === "string" ? v : JSON.stringify(v, null, 2));

function when(e: RunEvent): { short: string; full: string } {
  const d = new Date(e.time);
  return { short: d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }), full: `#${e.seq} ${e.type} · ${d.toLocaleString()}` };
}

// Block is a monospace box that scrolls inside itself, for output, logs
// and diffs: long lines scroll sideways, long output down (the mock's .diff and .out).
function Block({ children, className, tall = false }: { children: ReactNode; className?: string; tall?: boolean }) {
  return (
    <pre className={cn("mono mt-1.5 overflow-auto bg-card px-2 py-1.5 text-[12.5px] leading-[1.55] font-medium whitespace-pre scroll-thin", tall ? "max-h-96" : "max-h-72", className)}>
      {children}
    </pre>
  );
}

// Ev is one event as the mock's boxed row (.ev): its time in mono, its role or
// kind in mono capitals in the primary colour, then what it says.
function Ev({ e, label: name, tone, children, className, role }: { e: RunEvent; label?: string; tone?: string; children?: ReactNode; className?: string; role?: string }) {
  const t = when(e);
  return (
    <div role={role} className={cn("bg-bg px-2 py-1.5 outline-1 -outline-offset-1 outline-line [overflow-wrap:anywhere]", className)}>
      <time dateTime={e.time} title={t.full} className="mono tnum mr-2 text-xs font-medium text-muted-fg">{t.short}</time>
      <span className={cn("mono mr-2 text-xs font-semibold tracking-[0.04em] text-primary uppercase", tone)}>{name ?? label(e)}</span>
      {children}
    </div>
  );
}

function Diff({ text }: { text: string }) {
  const tone = { add: "text-ok", del: "text-bad", hunk: "text-muted-fg", context: "" };
  return (
    <Block tall>
      {text.split("\n").map((l, i) => <span key={i} className={cn("block", tone[diffLine(l)])}>{l || " "}</span>)}
    </Block>
  );
}

const lineTone = (l: string): string =>
  /: exit 0\b|^\S+ pass\b|: success\b/.test(l) ? "text-ok" : /: exit [1-9]|did not run|^\S+ fail\b|: failure\b|no verdict|no longer there/.test(l) ? "text-bad" : "";

const verdictStatus: Record<string, string> = { pass: "succeeded", fail: "failed", escalated: "awaiting_human" };
const verdictLabel: Record<string, string> = { pass: "passed", fail: "failed", escalated: "escalated" };

function GateResult({ e }: { e: RunEvent }) {
  const [head, ...lines] = summary(e).split("\n");
  const v = str(e.payload.verdict);
  return (
    <Ev e={e}>
      <span className="mono mr-2 text-[13px]">{head}</span>
      <StatusBadge status={verdictStatus[v] ?? v} label={verdictLabel[v] ?? v} />
      {lines.length > 0 && (
        <Block className="whitespace-pre-wrap [overflow-wrap:anywhere]">
          {lines.map((l, i) => <span key={i} className={cn("block", lineTone(l))}>{l}</span>)}
        </Block>
      )}
    </Ev>
  );
}

// ToolRow is a tool call, folded to its tool and input; open, it shows the
// whole input and the result. A shell command's output shows open.
function ToolRow({ row }: { row: Extract<Row, { kind: "tool" }> }) {
  const shell = isShell(row);
  const [open, setOpen] = useState(shell);
  const input = row.call.payload.input;
  const first = summary(row.call);
  const whole = str(input);
  const failed = isError(row.result);
  const result = row.result ? (row.result.type === "command_output" ? str(row.result.payload.output) : str(row.result.payload.content)) : "";
  const t = when(row.call);
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="bg-bg px-2 py-1.5 outline-1 -outline-offset-1 outline-line">
      <CollapsibleTrigger className="flex w-full min-w-0 cursor-pointer items-center gap-2 text-left text-[13px]">
        <ChevronRightIcon aria-hidden="true" className={cn("size-3 shrink-0 text-muted-fg transition-transform", open && "rotate-90")} />
        <time dateTime={row.call.time} title={t.full} className="mono tnum shrink-0 text-xs font-medium text-muted-fg">{t.short}</time>
        <span className="mono shrink-0 text-xs font-semibold tracking-[0.04em] text-primary uppercase">{shell ? "command" : str(row.call.payload.name) || "tool"}</span>
        <span className="mono min-w-0 flex-1 truncate text-xs font-medium text-muted-fg">{first.split("\n")[0]}</span>
        {!row.result && <span className="shrink-0 text-xs2 text-muted-fg">no result yet</span>}
        {failed && <span className="shrink-0 text-xs2 font-medium text-bad">error</span>}
      </CollapsibleTrigger>
      <CollapsibleContent>
        {shell ? (first.includes("\n") || first.length > 100) && <Block className="whitespace-pre-wrap [overflow-wrap:anywhere]">{first}</Block>
          : whole !== "" && <Block>{whole}</Block>}
        {row.result && (
          <>
            <div className="mt-2 field-label">{row.result.type === "command_output" ? "Output" : "Result"}</div>
            <Block tall className={cn(failed && "text-bad")}>{result || "(empty)"}</Block>
          </>
        )}
      </CollapsibleContent>
    </Collapsible>
  );
}

function PendingAnswer({ e }: { e: RunEvent }) {
  const questions = useQuery(questionsQuery()).data ?? [];
  const q = questions.find((x) => x.step_run_id === e.step_run_id && x.question === str(e.payload.question));
  if (!q) return null;
  return (
    <div className="mt-2">
      <QuestionAnswer question={q} />
    </div>
  );
}

const text = "text-[13px] leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]";

function EventRow({ e, role }: { e: RunEvent; role?: string }) {
  const body = summary(e);
  switch (e.type) {
    case "assistant_message":
      return <Ev e={e} label={role}><span className={text}>{body}</span></Ev>;
    case "command_output":
    case "tool_result":
      return <Ev e={e}><Block tall className={cn(isError(e) && "text-bad")}>{body || "(empty)"}</Block></Ev>;
    case "file_diff":
      return (
        <Ev e={e}>
          <span className="mono text-xs font-medium text-muted-fg">{str(e.payload.path)}</span>
          <Diff text={str(e.payload.diff)} />
        </Ev>
      );
    case "build_log":
      return <Ev e={e}><Block tall>{body}</Block></Ev>;
    case "gate_result":
      return <GateResult e={e} />;
    case "error":
      return <Ev e={e} role="alert" tone="text-bad" className="bg-bad-soft"><span className={cn(text, "text-bad")}>{body}</span></Ev>;
    case "question":
      return (
        <Ev e={e} tone="text-warn" className="bg-warn-soft">
          <span className={text}>{str(e.payload.question)}</span>
          <PendingAnswer e={e} />
        </Ev>
      );
    case "intervention":
      return <Ev e={e} className={e.payload.action === "abort" ? "bg-bad-soft" : "bg-primary-soft"}><span className={text}>{body}</span></Ev>;
    case "findings":
    case "report":
    case "issue_comment":
      return <Ev e={e}><span className={text}>{body}</span></Ev>;
    case "issue_opened":
      return (
        <Ev e={e} role={e.payload.error ? "alert" : undefined} tone={e.payload.error ? "text-bad" : undefined} className={cn(Boolean(e.payload.error) && "bg-bad-soft")}>
          <span className={text}>
            {e.payload.key
              ? <>Opened <IssueLink issueKey={str(e.payload.key)} title={str(e.payload.title)} />, a draft labelled agent-proposed</>
              : body}
          </span>
        </Ev>
      );
    case "image_build":
      return <Ev e={e}><span className={cn(text, e.payload.status === "failed" && "text-bad")}>{body}</span></Ev>;
    case "token_usage":
      return <Ev e={e}><span className="text-[13px] text-muted-fg">{body}</span></Ev>;
    case "done":
      return <Ev e={e}><span className={cn(text, e.payload.status === "failed" && "text-bad")}>{body}</span></Ev>;
    case "state_change":
    case "open_issue":
    case "factory_call":
      return <Ev e={e}><span className={text}>{body}</span></Ev>;
    default:
      return <Ev e={e}><Block className="whitespace-pre-wrap [overflow-wrap:anywhere]">{body}</Block></Ev>;
  }
}

// Transcript is the selected step's events in plain words (D67), following
// the end while it is live unless the person scrolled up.
export function Transcript({ events, follow, empty, role }: { events: RunEvent[]; follow: boolean; empty: ReactNode; role?: string }) {
  const box = useRef<HTMLDivElement>(null);
  const stick = useRef(follow);
  const list = useMemo(() => rows(events), [events]);
  const [first] = events;
  const startKey = first ? `${first.step_run_id ?? "run"}:${first.seq}` : "";
  // A step opened while it runs starts at its end; a finished one at its start.
  useLayoutEffect(() => {
    const el = box.current;
    stick.current = follow;
    if (el) el.scrollTop = follow ? el.scrollHeight : 0;
  }, [startKey, follow]);
  useLayoutEffect(() => {
    const el = box.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [list.length]);
  if (events.length === 0) return <div className="mt-2.5 px-4 py-10 text-center text-[13px] text-muted-fg">{empty}</div>;
  return (
    <div ref={box} role="log" aria-label="Transcript" className="mt-2.5 grid max-h-[70vh] gap-2 overflow-y-auto text-[13px] scroll-thin"
      onScroll={(ev) => {
        const el = ev.currentTarget;
        stick.current = atBottom(el.scrollTop, el.clientHeight, el.scrollHeight);
      }}>
      {list.map((r) => (r.kind === "tool" ? <ToolRow key={r.call.seq} row={r} /> : <EventRow key={r.event.seq} e={r.event} role={role} />))}
    </div>
  );
}
