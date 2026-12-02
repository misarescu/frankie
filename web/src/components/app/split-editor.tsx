// The split of a story across repositories as an editor (D198): one sub-issue
// per repository, each with its repository, text and the contract between its
// part and the others, and the order between them, each dependency either
// merged together or after the other is released. Sub-issues already written
// to the git host are locked and show their keys.

import { ChevronDownIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useId, useState } from "react";
import { IssueLink } from "@/components/app/IssueLink";
import { TypeIcon } from "@/components/app/TypeIcon";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import {
  canOrder, dropEdge, EDGE_MODES, MAX_ITEM_TITLE, newSplitItem, removeSplitItem, repositoriesLeft, setEdge, splitEdge, updateItem,
  type EdgeMode, type PlanEdge, type PlanItem,
} from "@/plan";

const selectClass = "h-9 w-full min-w-0 rounded-md border border-line bg-card px-2.5 text-[13px] disabled:opacity-60";

type Ctx = {
  items: PlanItem[];
  edges: PlanEdge[];
  written: ReadonlyMap<string, string>;
  repositories: string[];
  flags: boolean;
  readOnly: boolean;
  onChange: (items: PlanItem[], edges: PlanEdge[]) => void;
};

// label is how an edge names a sub-issue: its repository, which is unique.
const label = (i: PlanItem | undefined) => i?.repository || i?.id || "?";

function SubIssue({ item, ctx }: { item: PlanItem; ctx: Ctx }) {
  const id = useId();
  const key = ctx.written.get(item.id);
  const locked = ctx.readOnly || key !== undefined;
  const patch = (p: Partial<PlanItem>) => ctx.onChange(updateItem(ctx.items, item.id, p), ctx.edges);
  // The repositories no other sub-issue is in: one sub-issue per repository.
  const choices = ctx.repositories.filter((r) => r.toLowerCase() === (item.repository ?? "").toLowerCase() || repositoriesLeft(ctx.items, [r]).length > 0);
  return (
    <li className="min-w-0 rounded-md border border-line bg-card p-2.5">
      <div className="flex min-w-0 items-center gap-2 text-xs text-muted-fg">
        <TypeIcon type="task" />
        <span>sub-issue</span>
        <span className="mono rounded bg-muted px-1.5 py-0.5 text-fg" title="its name in this split">{item.id}</span>
        {key && <span className="inline-flex items-center gap-1">written as <IssueLink issueKey={key} /></span>}
        {!locked && (
          <Button type="button" variant="ghost" size="icon-sm" className="ml-auto" aria-label={`Remove ${item.id}`} title="Remove it from the split"
            onClick={() => { const r = removeSplitItem(ctx.items, ctx.edges, item.id); ctx.onChange(r.items, r.edges); }}>
            <Trash2Icon className="size-3.5" />
          </Button>
        )}
      </div>
      <div className="mt-1.5 space-y-1">
        <label htmlFor={`${id}-repo`} className="text-xs font-medium">Repository</label>
        {locked ? (
          <p id={`${id}-repo`} className="mono text-[13px]">{item.repository}</p>
        ) : (
          <select id={`${id}-repo`} className={selectClass} value={item.repository ?? ""} onChange={(e) => patch({ repository: e.target.value })}>
            {!item.repository && <option value="">Choose a repository</option>}
            {choices.map((r) => <option key={r} value={r}>{r}</option>)}
          </select>
        )}
      </div>
      {locked ? (
        <p className="mt-1.5 text-[13.5px] font-medium [overflow-wrap:anywhere]">{item.title}</p>
      ) : (
        <Input aria-label={`Title of ${item.id}`} className="mt-1.5" value={item.title} maxLength={MAX_ITEM_TITLE} autoComplete="off" placeholder="What changes in this repository"
          onChange={(e) => patch({ title: e.target.value })} />
      )}
      <Collapsible defaultOpen={!locked && item.title === ""}>
        <CollapsibleTrigger className="group mt-1.5 inline-flex cursor-pointer items-center gap-1 text-xs font-medium text-muted-fg hover:text-fg">
          <ChevronDownIcon className="size-3.5 transition-transform group-data-[state=closed]:-rotate-90" />
          {locked ? "Text and contract" : "Edit text and contract"}
        </CollapsibleTrigger>
        <CollapsibleContent className="mt-2 space-y-3">
          {locked ? (
            <div className="scroll-thin max-h-60 space-y-2 overflow-y-auto rounded-md bg-code px-3 py-2 text-[13px] leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]">
              <p>{item.body || <span className="text-muted-fg">(no text)</span>}</p>
              {item.contract && <p><span className="text-muted-fg">Contract: </span>{item.contract}</p>}
            </div>
          ) : (
            <>
              <div className="space-y-1">
                <label htmlFor={`${id}-body`} className="text-xs font-medium">Text <span className="font-normal text-muted-fg">(markdown; what to change in this repository)</span></label>
                <Textarea id={`${id}-body`} rows={5} value={item.body} onChange={(e) => patch({ body: e.target.value })} />
              </div>
              <div className="space-y-1">
                <label htmlFor={`${id}-contract`} className="text-xs font-medium">Contract <span className="font-normal text-muted-fg">(what this part gives to or expects from the others)</span></label>
                <Textarea id={`${id}-contract`} rows={3} value={item.contract ?? ""} onChange={(e) => patch({ contract: e.target.value })} />
              </div>
              {ctx.flags && (
                <div className="space-y-1">
                  <label htmlFor={`${id}-flag`} className="text-xs font-medium">Feature flag <span className="font-normal text-muted-fg">(the story's, when left empty)</span></label>
                  <Input id={`${id}-flag`} className="mono" value={item.flag ?? ""} autoComplete="off" placeholder="new-ui"
                    onChange={(e) => patch({ flag: e.target.value.trim() || undefined })} />
                </div>
              )}
            </>
          )}
        </CollapsibleContent>
      </Collapsible>
    </li>
  );
}

function Order({ ctx }: { ctx: Ctx }) {
  const id = useId();
  const [to, setTo] = useState("");
  const [from, setFrom] = useState("");
  const [mode, setMode] = useState<EdgeMode>("together");
  const byID = new Map(ctx.items.map((i) => [i.id, i]));
  const fromOptions = ctx.items.filter((i) => to !== "" && canOrder(ctx.items, ctx.edges, i.id, to));
  const add = () => {
    if (to === "" || from === "") return;
    ctx.onChange(ctx.items, setEdge(ctx.edges, from, to, mode));
    setTo("");
    setFrom("");
  };
  const modeHint = EDGE_MODES.find((m) => m.value === mode)?.hint;
  return (
    <section aria-label="Order of the sub-issues" className="mt-4 space-y-2">
      <h4 className="text-xs font-medium">Order <span className="font-normal text-muted-fg">· how the sub-issues depend on each other</span></h4>
      {ctx.edges.length === 0 ? (
        <p className="text-xs text-muted-fg">No dependencies: the sub-issues are independent and merge on their own.</p>
      ) : (
        <ul className="space-y-1.5">
          {ctx.edges.map((e) => {
            const fixed = ctx.readOnly || ctx.written.has(e.to);
            const name = `${label(byID.get(e.to))} waits for ${label(byID.get(e.from))}`;
            return (
              <li key={`${e.from}>${e.to}`} className="flex min-w-0 flex-wrap items-center gap-2 rounded-md border border-line bg-card px-2.5 py-1.5 text-[13px]">
                <span className="min-w-0 [overflow-wrap:anywhere]"><span className="mono">{label(byID.get(e.to))}</span> waits for <span className="mono">{label(byID.get(e.from))}</span></span>
                {fixed ? (
                  <span className="rounded bg-muted px-1.5 py-0.5 text-xs">{EDGE_MODES.find((m) => m.value === e.mode)?.label}</span>
                ) : (
                  <select aria-label={`How ${name}`} className={`${selectClass} ml-auto !w-auto`} value={e.mode}
                    onChange={(ev) => ctx.onChange(ctx.items, setEdge(ctx.edges, e.from, e.to, ev.target.value as EdgeMode))}>
                    {EDGE_MODES.map((m) => <option key={m.value} value={m.value}>{m.label}</option>)}
                  </select>
                )}
                {!fixed && (
                  <Button type="button" variant="ghost" size="icon-sm" aria-label={`Remove: ${name}`} onClick={() => ctx.onChange(ctx.items, dropEdge(ctx.edges, e.from, e.to))}>
                    <Trash2Icon className="size-3.5" />
                  </Button>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {!ctx.readOnly && ctx.items.length > 1 && (
        <div className="grid gap-2 rounded-md border border-dashed border-line p-2.5 sm:grid-cols-[1fr_1fr_auto_auto] sm:items-end">
          <div className="space-y-1">
            <label htmlFor={`${id}-to`} className="text-xs font-medium">This one</label>
            <select id={`${id}-to`} className={selectClass} value={to} onChange={(e) => { setTo(e.target.value); setFrom(""); }}>
              <option value="">Choose a sub-issue</option>
              {ctx.items.filter((i) => !ctx.written.has(i.id)).map((i) => <option key={i.id} value={i.id}>{label(i)}</option>)}
            </select>
          </div>
          <div className="space-y-1">
            <label htmlFor={`${id}-from`} className="text-xs font-medium">waits for</label>
            <select id={`${id}-from`} className={selectClass} value={from} disabled={to === ""} onChange={(e) => setFrom(e.target.value)}>
              <option value="">{to === "" ? "Choose the first one" : fromOptions.length === 0 ? "Nothing it can wait for" : "Choose a sub-issue"}</option>
              {fromOptions.map((i) => <option key={i.id} value={i.id}>{label(i)}</option>)}
            </select>
          </div>
          <div className="space-y-1">
            <label htmlFor={`${id}-mode`} className="text-xs font-medium">How</label>
            <select id={`${id}-mode`} className={selectClass} value={mode} onChange={(e) => setMode(e.target.value as EdgeMode)}>
              {EDGE_MODES.map((m) => <option key={m.value} value={m.value}>{m.label}</option>)}
            </select>
          </div>
          <Button type="button" variant="outline" disabled={to === "" || from === "" || !!splitEdge(ctx.edges, from, to)} onClick={add}><PlusIcon className="size-3.5" />Add</Button>
          {to !== "" && fromOptions.length === 0 && (
            <p role="status" className="text-xs text-muted-fg sm:col-span-4">Nothing can be added for {label(byID.get(to))}: every other sub-issue is ordered with it already, or would wait in a circle.</p>
          )}
          {modeHint && <p className="text-xs text-muted-fg sm:col-span-4">{modeHint}.</p>}
        </div>
      )}
    </section>
  );
}

// SplitEditor lists a split's sub-issues and the order between them, and edits
// them through onChange unless it is read-only.
export function SplitEditor({ items, edges, written, repositories, flags, readOnly, onChange }: {
  items: PlanItem[]; edges: PlanEdge[]; written: { id: string; key: string }[]; repositories: string[]; flags: boolean; readOnly: boolean;
  onChange: (items: PlanItem[], edges: PlanEdge[]) => void;
}) {
  const ctx: Ctx = { items, edges, written: new Map(written.map((w) => [w.id, w.key])), repositories, flags, readOnly, onChange };
  const free = repositoriesLeft(items, repositories);
  return (
    <div>
      <ul className="space-y-2">{items.map((i) => <SubIssue key={i.id} item={i} ctx={ctx} />)}</ul>
      {!readOnly && free.length > 0 && (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          <span className="text-xs text-muted-fg">Add a sub-issue in</span>
          {free.map((r) => (
            <Button key={r} type="button" variant="outline" size="sm" onClick={() => onChange([...items, newSplitItem(items, r)], edges)}>
              <PlusIcon className="size-3.5" />{r}
            </Button>
          ))}
        </div>
      )}
      <Order ctx={ctx} />
    </div>
  );
}
