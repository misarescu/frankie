import { Fragment } from "react";
import { AppLink } from "@/components/app/AppLink";
import { Cost } from "@/components/app/Cost";
import { IssueLink } from "@/components/app/IssueLink";
import { IssueProgress } from "@/components/app/IssueProgress";
import { StatusBadge } from "@/components/app/StatusBadge";
import { TypeTag } from "@/components/app/TypeIcon";
import { Checkbox } from "@/components/ui/checkbox";
import { listSelectable, waitsFor, type BoardRow, type Inbox } from "@/board";
import { isAgentProposed, isFinished, leafStatuses, type IssueSummary } from "@/issues";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import { statusLabel } from "@/status";

const th = "px-2 py-[7px] font-semibold whitespace-nowrap";
// At phone width a row is a card: the issue on its first line, the rest
// wrapping beneath it.
const cell = "px-2 py-2 align-middle max-md:p-0";

// BoardTree is the board's list view: the issue hierarchy as a table whose
// parents fold, each row with what the issue waits for, its cost, change
// request and latest run, and a checkbox to start it.
export function BoardTree({ rows, issues, inbox, selected, onSelect, collapsed, onCollapse }: {
  rows: BoardRow[];
  issues: IssueSummary[];
  inbox: Inbox | undefined;
  selected: ReadonlySet<string>;
  onSelect: (key: string, on: boolean) => void;
  collapsed: ReadonlySet<string>;
  onCollapse: (key: string) => void;
}) {
  const byKey = new Map(issues.map((i) => [i.key, i]));
  const parents = new Set(issues.flatMap((i) => (i.parent ? [i.parent] : [])));
  return (
    <table className="w-full text-[13px] [--indent:20px] max-md:block max-md:[--indent:12px]">
      <thead className="border-b border-edge text-left field-label max-md:hidden">
        <tr>
          <th className="w-8 px-3 py-2"><span className="sr-only">Select</span></th>
          <th className={th}>Issue</th>
          <th className={th}>Status</th>
          <th className={th}>Waits for</th>
          <th className={cn(th, "text-right")}>Cost</th>
          <th className={th}>Change request</th>
          <th className={cn(th, "pr-3")}>Latest run</th>
        </tr>
      </thead>
      <tbody className="max-md:block">
        {rows.map(({ issue: i, depth, children }) => {
          const finished = isFinished(i.status);
          const parent = parents.has(i.key);
          const folded = collapsed.has(i.key);
          const waits = waitsFor(i, byKey, inbox);
          return (
            <tr
              key={i.key}
              data-state={selected.has(i.key) ? "selected" : undefined}
              className={cn(
                "border-b border-line last:border-0 hover:bg-hover data-[state=selected]:bg-primary-soft/60",
                "max-md:flex max-md:flex-wrap max-md:items-center max-md:gap-x-3 max-md:gap-y-1.5 max-md:px-3 max-md:py-2.5",
                finished && "text-muted-fg",
              )}
            >
              <td className="w-8 px-3 py-2 align-middle max-md:w-auto max-md:p-0">
                {listSelectable(i, parents) && (
                  <Checkbox
                    aria-label={`select ${i.key}`}
                    checked={selected.has(i.key)}
                    onCheckedChange={(v) => onSelect(i.key, v === true)}
                  />
                )}
              </td>
              <td className={cn(cell, "max-md:min-w-0 max-md:flex-1 max-md:basis-[calc(100%-1.75rem)]")}>
                <div className="flex min-w-0 items-start gap-2" style={{ paddingLeft: `calc(${depth} * var(--indent))` }}>
                  {children > 0 ? (
                    <button
                      type="button"
                      aria-label={`${folded ? "expand" : "collapse"} ${i.key}`}
                      aria-expanded={!folded}
                      onClick={() => onCollapse(i.key)}
                      className="mono w-3 shrink-0 cursor-pointer text-muted-fg hover:text-fg"
                    >
                      <span aria-hidden="true">{folded ? "▸" : "▾"}</span>
                    </button>
                  ) : (
                    <span className="w-3 shrink-0" />
                  )}
                  <span className="mt-px"><TypeTag type={i.type} /></span>
                  <span className="mono mt-px shrink-0 text-xs text-muted-fg">{i.key}</span>
                  <AppLink href={paths.issue(i.key)} className={cn("line-clamp-2 min-w-0 [overflow-wrap:anywhere] link", finished && "line-through decoration-[1.5px] text-muted-fg")} title={i.title}>
                    {i.title}
                  </AppLink>
                  {isAgentProposed(i.labels) && i.status === "draft" && (
                    <span className="mono mt-px shrink-0 px-1 text-[11px] font-semibold tracking-[0.05em] uppercase text-primary outline-1 -outline-offset-1 outline-current" title="an agent proposed it while working on another issue; it waits for a person">agent-proposed</span>
                  )}
                  {i.stopped_at && !finished && (
                    <span className="mono mt-px shrink-0 px-1 text-[11px] font-semibold tracking-[0.05em] uppercase text-muted-fg outline-1 -outline-offset-1 outline-current" title="a person stopped it; it waits until someone starts it again">stopped</span>
                  )}
                  {i.start_requested_at && !finished && (
                    <span className="mono mt-px shrink-0 px-1 text-[11px] font-semibold tracking-[0.05em] uppercase text-muted-fg outline-1 -outline-offset-1 outline-current" title="someone asked to start it">requested</span>
                  )}
                </div>
              </td>
              <td className={cn(cell, "max-md:ml-7")}>
                <div className="flex items-center gap-3 whitespace-nowrap">
                  <StatusBadge status={i.status} />
                  {parent && <IssueProgress statuses={leafStatuses(issues, i.key)} />}
                </div>
              </td>
              <td className={cn(cell, waits.length === 0 && "max-md:hidden")}>
                {waits.length === 0 && <span className="text-muted-fg">—</span>}
                {waits.length > 0 && (
                  <span className="text-xs [overflow-wrap:anywhere]">
                    <span className="text-muted-fg md:hidden">waits for </span>
                    {waits.map((w, n) => (
                      <Fragment key={w.kind === "issue" ? w.key : w.text}>
                        {n > 0 && ", "}
                        <span className="whitespace-nowrap">
                        {w.kind === "issue" ? (
                          <IssueLink issueKey={w.key} />
                        ) : w.external ? (
                          <a href={w.href} target="_blank" rel="noreferrer" className="whitespace-nowrap text-warn hover:underline">{w.text}</a>
                        ) : (
                          <AppLink href={w.href} className="whitespace-nowrap text-warn hover:underline">{w.text}</AppLink>
                        )}
                        </span>
                      </Fragment>
                    ))}
                  </span>
                )}
              </td>
              <td className={cn(cell, "text-right whitespace-nowrap max-md:text-left", !parent && i.cost_usd <= 0 && "max-md:hidden")}>
                <Cost own={i.cost_usd} total={i.total_cost_usd} parent={parent} />
              </td>
              <td className={cn(cell, !i.change_request && "max-md:hidden")}>
                {i.change_request ? (
                  <a
                    href={i.change_request.url}
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex items-center gap-1 text-xs whitespace-nowrap link"
                    title={`change request #${i.change_request.number}, ${i.change_request.status}${(i.change_request.count ?? 1) > 1 ? `; ${i.change_request.count} change requests, one in each repository` : ""}`}
                  >
                    #{i.change_request.number}
                    {(i.change_request.count ?? 1) > 1 && <span className="text-muted-fg">+{(i.change_request.count ?? 1) - 1}</span>}
                  </a>
                ) : <span className="text-muted-fg">—</span>}
              </td>
              <td className={cn(cell, "pr-3 max-md:pr-0", !i.latest_run && "max-md:hidden")}>
                {i.latest_run ? (
                  <AppLink href={paths.run(i.latest_run.id)} className="text-xs link" title="open its latest run">
                    {statusLabel(i.latest_run.status)}
                  </AppLink>
                ) : <span className="text-muted-fg">—</span>}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
