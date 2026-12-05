// The planner's breakdown as a tree a person edits in place (D178): each
// issue's title and description, the items it waits for, its feature flag, and
// removing it with what is under it. Issues already written to the git host
// are locked and show their keys.

import { ChevronDownIcon, Trash2Icon } from "lucide-react";
import { useId } from "react";
import { IssueLink } from "@/components/app/IssueLink";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { cn } from "@/lib/utils";
import { blockerOptions, MAX_ITEM_TITLE, planTree, removeItem, toggleBlocker, updateItem, type PlanItem, type PlanNode } from "@/plan";

type Ctx = {
  items: PlanItem[];
  written: ReadonlyMap<string, string>;
  flags: boolean;
  readOnly: boolean;
  onChange: (items: PlanItem[]) => void;
};

function Item({ node, ctx, depth }: { node: PlanNode; ctx: Ctx; depth: number }) {
  const { item } = node;
  const id = useId();
  const key = ctx.written.get(item.id);
  const locked = ctx.readOnly || key !== undefined;
  const options = locked ? [] : blockerOptions(ctx.items, item.id);
  const blockers = item.blocked_by ?? [];
  const patch = (p: Partial<PlanItem>) => ctx.onChange(updateItem(ctx.items, item.id, p));
  const below = node.children.length;
  return (
    <li className="min-w-0">
      <div className="border border-line bg-card p-2.5">
        <div className="flex min-w-0 items-center gap-2 text-xs text-muted-fg">
          <span className={cn("mono px-[5px] py-px text-[11px] font-semibold tracking-[0.04em] uppercase outline outline-1 -outline-offset-1 outline-current", item.type === "story" ? "text-primary" : item.type === "bug" ? "text-bad" : "text-muted-fg")}>{item.type}</span>
          <span className="mono bg-muted px-1.5 py-0.5 text-fg" title="its name in this plan">{item.id}</span>
          {key && <span className="inline-flex items-center gap-1">written as <IssueLink issueKey={key} /></span>}
          {!locked && (
            <Button type="button" variant="ghost" size="icon-sm" className="ml-auto"
              aria-label={below > 0 ? `Remove ${item.id} and the ${below} under it` : `Remove ${item.id}`}
              title={below > 0 ? `Remove it and the ${below} under it` : "Remove it from the plan"}
              onClick={() => ctx.onChange(removeItem(ctx.items, item.id))}>
              <Trash2Icon className="size-3.5" />
            </Button>
          )}
        </div>
        {locked ? (
          <p className="mt-1 text-[13.5px] font-medium [overflow-wrap:anywhere]">{item.title}</p>
        ) : (
          <Input aria-label={`Title of ${item.id}`} className="mt-1.5" value={item.title} maxLength={MAX_ITEM_TITLE} autoComplete="off"
            onChange={(e) => patch({ title: e.target.value })} />
        )}
        {blockers.length > 0 && (
          <p className="mt-1.5 flex flex-wrap items-center gap-1 text-xs text-muted-fg">
            waits for {blockers.map((b) => <span key={b} className="mono bg-muted px-1.5 py-0.5 text-fg">{b}</span>)}
          </p>
        )}
        {item.flag && locked && <p className="mt-1 text-xs text-muted-fg">flag <span className="mono">{item.flag}</span></p>}
        <Collapsible>
          <CollapsibleTrigger className="group mt-1.5 inline-flex cursor-pointer items-center gap-1 text-xs font-medium text-muted-fg hover:text-fg">
            <ChevronDownIcon className="size-3.5 transition-transform group-data-[state=closed]:-rotate-90" />
            {locked ? "Description" : "Edit description, blockers and flag"}
          </CollapsibleTrigger>
          <CollapsibleContent className="mt-2 space-y-3">
            {locked ? (
              <div className="scroll-thin max-h-60 overflow-y-auto bg-code px-3 py-2 text-[13px] leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]">
                {item.body || <span className="text-muted-fg">(no description)</span>}
              </div>
            ) : (
              <>
                <div className="space-y-1">
                  <label htmlFor={`${id}-body`} className="field-label">Description <span className="font-normal text-muted-fg">(markdown)</span></label>
                  <Textarea id={`${id}-body`} rows={5} value={item.body} onChange={(e) => patch({ body: e.target.value })} />
                </div>
                {ctx.flags && item.type !== "bug" && (
                  <div className="space-y-1">
                    <label htmlFor={`${id}-flag`} className="field-label">Feature flag <span className="font-normal text-muted-fg">(the change ships behind it)</span></label>
                    <Input id={`${id}-flag`} className="mono" value={item.flag ?? ""} autoComplete="off" placeholder="new-ui"
                      onChange={(e) => patch({ flag: e.target.value.trim() || undefined })} />
                  </div>
                )}
                <fieldset className="space-y-1">
                  <legend className="mb-1 text-xs font-medium">Waits for{blockers.length > 0 && <span className="font-normal text-muted-fg"> · {blockers.length} chosen</span>}</legend>
                  {options.length === 0 ? (
                    <p className="text-xs text-muted-fg">No other issue of the plan can block it.</p>
                  ) : (
                    <ul className="scroll-thin max-h-40 overflow-y-auto border border-line">
                      {options.map((o) => (
                        <li key={o.id}>
                          <label className="flex cursor-pointer items-start gap-2 px-3 py-1.5 text-[13px] hover:bg-hover">
                            <Checkbox className="mt-0.5" checked={blockers.includes(o.id)} aria-label={`${item.id} waits for ${o.id}`}
                              onCheckedChange={(v) => ctx.onChange(toggleBlocker(ctx.items, item.id, o.id, v === true))} />
                            <span className="min-w-0 [overflow-wrap:anywhere]"><span className="mono text-[12.5px]">{o.id}</span> {o.title || <span className="text-muted-fg">(untitled)</span>}</span>
                          </label>
                        </li>
                      ))}
                    </ul>
                  )}
                </fieldset>
              </>
            )}
          </CollapsibleContent>
        </Collapsible>
      </div>
      {node.children.length > 0 && <Tree nodes={node.children} ctx={ctx} depth={depth + 1} />}
    </li>
  );
}

function Tree({ nodes, ctx, depth }: { nodes: PlanNode[]; ctx: Ctx; depth: number }) {
  return (
    <ul className={depth === 0 ? "space-y-2" : "mt-2 ml-2 space-y-2 border-l-2 border-line pl-2 sm:ml-4 sm:pl-3"}>
      {nodes.map((n) => <Item key={n.item.id} node={n} ctx={ctx} depth={depth} />)}
    </ul>
  );
}

// PlanEditor lists a breakdown's stories with the tasks under them, and edits
// it through onChange unless it is read-only.
export function PlanEditor({ items, written, flags, readOnly, onChange }: {
  items: PlanItem[]; written: { id: string; key: string }[]; flags: boolean; readOnly: boolean; onChange: (items: PlanItem[]) => void;
}) {
  const ctx: Ctx = { items, written: new Map(written.map((w) => [w.id, w.key])), flags, readOnly, onChange };
  return <Tree nodes={planTree(items)} ctx={ctx} depth={0} />;
}
