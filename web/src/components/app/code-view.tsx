import { CheckCircle2Icon, FileCode2Icon, FileTextIcon, FolderIcon, Loader2Icon, XIcon } from "lucide-react";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { CodeEditor, type EditorProblem } from "@/components/app/CodeEditor";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import { fileTree, usersOf, type FileEntry } from "@/workflow-files";
import { outlineOf, problemLine, stepAtLine, type StepOutline } from "@/workflow-yaml";
import type { ModelOption, Validation } from "@/workflows";

const markTone = { M: "text-warn", A: "text-ok", D: "text-bad" } as const;

function FileMark({ e }: { e: FileEntry }) {
  if (e.mark) return <span className={cn("mono w-3 shrink-0 text-center text-xs font-semibold", markTone[e.mark])} title={{ M: "modified", A: "added", D: "deleted" }[e.mark]} aria-label={{ M: "modified", A: "added", D: "deleted" }[e.mark]}>{e.mark}</span>;
  return <span className="w-3 shrink-0" />;
}

function Tree({ entries, selected, onSelect }: { entries: FileEntry[]; selected: string | undefined; onSelect: (path: string) => void }) {
  const folders = fileTree(entries);
  return (
    <nav aria-label="Files of .factory" className="min-w-0 space-y-2 text-[13px]">
      <p className="mono flex items-center gap-1.5 px-1 text-xs font-medium text-muted-fg"><FolderIcon className="size-3.5" aria-hidden />.factory</p>
      {folders.map((f) => (
        <div key={f.dir} className="space-y-0.5" style={{ paddingLeft: `${(f.depth) * 12}px` }}>
          <p className="mono flex items-center gap-1.5 px-1 text-xs text-muted-fg"><FolderIcon className="size-3" aria-hidden />{f.dir.split("/").pop()}</p>
          <ul>
            {f.files.map((e) => (
              <li key={e.path}>
                <button type="button" onClick={() => onSelect(e.path)} aria-current={e.path === selected ? "page" : undefined}
                  className={cn("flex w-full cursor-pointer items-center gap-1.5 rounded-md px-1.5 py-1 text-left", e.path === selected ? "bg-primary-soft text-fg" : "hover:bg-muted",
                    e.greyed ? "text-muted-fg" : "", e.removed ? "line-through" : "")}>
                  {e.kind === "prompt" ? <FileTextIcon className="size-3.5 shrink-0 text-muted-fg" aria-hidden /> : <FileCode2Icon className="size-3.5 shrink-0 text-muted-fg" aria-hidden />}
                  <span className="mono min-w-0 flex-1 truncate text-[12.5px]" title={e.greyed ? `${e.path} (built in)` : e.path}>{e.path.split("/").pop()}</span>
                  <FileMark e={e} />
                </button>
              </li>
            ))}
          </ul>
        </div>
      ))}
      <p className="px-1 text-xs text-muted-fg">Built-in files are greyed. Edit one and it becomes the repo's own copy.</p>
    </nav>
  );
}

function Preview({ entry, entries, line }: { entry: FileEntry; entries: FileEntry[]; line: number }) {
  const result = useMemo(() => (entry.kind === "workflow" ? outlineOf(entry.content) : undefined), [entry]);
  const o = result?.outline;
  const current = o ? stepAtLine(o, line) : undefined;
  const users = entry.kind === "role" ? usersOf(entries, entry.name) : [];
  return (
    <section aria-label="Preview" className="min-w-0 space-y-2">
      <div className="flex items-baseline gap-2"><h3 className="text-[13px] font-semibold">Preview</h3><span className="text-xs text-muted-fg">{o ? "follows the cursor" : ""}</span></div>
      {entry.kind === "workflow" && !o && <p className="text-xs text-muted-fg">{result?.error ?? "Nothing to show."}</p>}
      {o && (
        <ol className="space-y-1 text-[12.5px]">
          {o.steps.map((s, i) => <PreviewStep key={`${s.id}-${i}`} s={s} on={current?.id === s.id} />)}
        </ol>
      )}
      {entry.kind === "role" && (
        <p className="text-xs text-muted-fg">{users.length > 0 ? <>Used by {users.map((u, i) => <span key={u}>{i > 0 && ", "}<span className="mono text-fg">{u}</span></span>)}.</> : "No workflow runs it."}</p>
      )}
      {entry.kind === "prompt" && <p className="text-xs text-muted-fg">The system prompt of the role that names this file.</p>}
    </section>
  );
}

function PreviewStep({ s, on }: { s: StepOutline; on: boolean }) {
  const sub = s.kind === "agent" ? s.role : s.kind === "gate" ? `${s.gate?.type} gate${s.gate?.goto ? `, ${s.gate.maxLoops ?? "?"} loops` : ""}` : s.kind === "action" ? s.action : `in parallel${s.gate?.require ? `, ${s.gate.require} must approve` : ""}`;
  return (
    <li className={cn("rounded-md border px-2.5 py-1.5", on ? "border-primary bg-primary-soft" : "border-line")} aria-current={on ? "true" : undefined}>
      <span className="mono font-medium">{s.id}</span> <span className="text-muted-fg [overflow-wrap:anywhere]">{sub}</span>
      {s.branches && s.branches.length > 0 && (
        <ul className="mt-1 space-y-0.5 border-l border-line pl-2 text-xs text-muted-fg">
          {s.branches.map((b) => <li key={b.id} className="[overflow-wrap:anywhere]"><span className="mono text-fg">{b.id}</span>{b.model ? ` · ${b.model}` : ""}</li>)}
        </ul>
      )}
    </li>
  );
}

// CodeView is every `.factory/` file of the project as a person edits it: a
// tree with M, A and D marks, the files opened as tabs, a real editor with the
// control plane's problems on the lines they name, a list of those problems and
// a compact preview of the steps. It edits the same drafts as the visual view.
export function CodeView({ entries, selected, onSelect, onEdit, onRevert, models, validation, checking, writable, header }: {
  entries: FileEntry[];
  selected: string | undefined;
  onSelect: (path: string | undefined) => void;
  onEdit: (path: string, text: string) => void;
  onRevert: (path: string) => void;
  models: ModelOption[];
  validation?: Validation;
  checking: boolean;
  writable: boolean;
  // The removal control of the open file.
  header: (e: FileEntry) => ReactNode;
}) {
  const [tabs, setTabs] = useState<string[]>(selected ? [selected] : []);
  const [line, setLine] = useState(1);
  const [reveal, setReveal] = useState<{ path: string; line: number; n: number } | undefined>();
  useEffect(() => { if (selected) setTabs((t) => (t.includes(selected) ? t : [...t, selected])); }, [selected]);
  const open = tabs.filter((p) => entries.some((e) => e.path === p));
  const entry = entries.find((e) => e.path === selected);

  const problems = useMemo(() => {
    if (!entry) return [];
    return (validation?.problems ?? []).filter((p) => p.path === entry.path).map((p): EditorProblem => ({ line: entry.kind === "workflow" ? problemLine(entry.content, p.message) : 1, message: p.message }));
  }, [entry, validation]);
  const all = (validation?.problems ?? []).map((p) => {
    const e = entries.find((x) => x.path === p.path);
    return { ...p, line: e?.kind === "workflow" ? problemLine(e.content, p.message) : 1 };
  });
  const close = (path: string) => {
    const next = tabs.filter((t) => t !== path);
    setTabs(next);
    if (path === selected) onSelect(next.at(-1));
  };
  const steps = entry?.kind === "workflow" ? outlineOf(entry.content).outline?.steps.length : undefined;

  return (
    <div className="grid gap-4 lg:grid-cols-[15rem_minmax(0,1fr)_16rem]">
      <div className="max-h-56 overflow-auto rounded-lg border border-line bg-sidebar p-2 lg:max-h-none"><Tree entries={entries} selected={selected} onSelect={onSelect} /></div>
      <div className="min-w-0 space-y-3">
        {open.length > 0 && (
          <div role="tablist" aria-label="Open files" className="scroll-thin flex gap-1 overflow-x-auto border-b border-line">
            {open.map((p) => {
              const e = entries.find((x) => x.path === p)!;
              return (
                <div key={p} className={cn("flex shrink-0 items-center rounded-t-md border border-b-0", p === selected ? "border-line bg-card" : "border-transparent text-muted-fg hover:bg-muted")}>
                  <button type="button" role="tab" aria-selected={p === selected} onClick={() => onSelect(p)} className="mono flex cursor-pointer items-center gap-1.5 py-1.5 pr-1 pl-2.5 text-xs">
                    {p.split("/").pop()}{e.mark && <span className={cn("font-semibold", markTone[e.mark])}>{e.mark}</span>}
                  </button>
                  <button type="button" aria-label={`Close ${p.split("/").pop()}`} onClick={() => close(p)} className="mr-1 cursor-pointer rounded p-0.5 hover:bg-hover"><XIcon className="size-3" /></button>
                </div>
              );
            })}
          </div>
        )}
        {!entry && <Alert>Pick a file in the tree to edit it.</Alert>}
        {entry && (
          <div className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs">
                <span className="mono [overflow-wrap:anywhere]">{entry.path}</span>
                {entry.greyed && <Badge tone="neutral">built-in</Badge>}
                {problems.length > 0 ? <span className="text-bad">{problems.length} {problems.length === 1 ? "problem" : "problems"}</span>
                  : validation?.ok && !checking ? <span className="flex items-center gap-1 text-ok"><CheckCircle2Icon className="size-3.5" aria-hidden />Valid{steps !== undefined ? `, ${steps} steps` : ""}</span> : null}
              </div>
              <div className="flex items-center gap-2">
                {entry.mark && entry.mark !== "D" && <Button variant="outline" size="sm" disabled={!writable} onClick={() => onRevert(entry.path)}>Revert this file</Button>}
              </div>
            </div>
            {header(entry)}
            {entry.greyed && <p className="text-xs text-muted-fg">Built in to Frankie. Editing it writes the repo's own copy, which then replaces it for this project.</p>}
            {entry.removed ? (
              <Alert tone="warn">This file is removed in your change. Undo the removal to edit it again.</Alert>
            ) : (
              <CodeEditor key={entry.path} value={entry.content} language={entry.kind === "prompt" ? "markdown" : "yaml"} readOnly={!writable} label={`Editor of ${entry.path}`}
                problems={problems} models={models} onCursorLine={setLine} reveal={reveal?.path === entry.path ? reveal : undefined} onChange={(text) => onEdit(entry.path, text)}
                className="h-[26rem] overflow-hidden rounded-lg border border-line" />
            )}
          </div>
        )}
        <section aria-label="Problems" className="space-y-1.5">
          <div className="flex items-baseline gap-2">
            <h3 className="text-[13px] font-semibold">Problems</h3>
            <span className="text-xs text-muted-fg">{all.length}</span>
            <span className="text-xs text-muted-fg">checked by the control plane as you type</span>
            {checking && <Loader2Icon className="size-3.5 animate-spin text-muted-fg" aria-label="Checking" />}
          </div>
          {all.length === 0 && <p className="text-xs text-muted-fg">{validation ? "None." : "No change yet: edit a file and it is checked as you type."}</p>}
          <ul className="space-y-1">
            {all.map((p, i) => (
              <li key={i}>
                <button type="button" onClick={() => { if (p.path) { onSelect(p.path); setReveal({ path: p.path, line: p.line, n: Date.now() }); } }} className="flex w-full cursor-pointer items-start gap-2 rounded-md border border-bad/40 bg-bad-soft px-2.5 py-1.5 text-left text-xs">
                  <span className="mono shrink-0">{(p.path ?? "change").split("/").pop()}{p.path ? `:${p.line}` : ""}</span>
                  <span className="[overflow-wrap:anywhere]">{p.message}</span>
                </button>
              </li>
            ))}
          </ul>
          {validation?.warnings.map((w, i) => <p key={i} className="text-xs text-warn [overflow-wrap:anywhere]">{w}</p>)}
        </section>
      </div>
      <div className="min-w-0">{entry && !entry.removed && <Preview entry={entry} entries={entries} line={line} />}</div>
    </div>
  );
}
