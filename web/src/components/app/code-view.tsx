import { Loader2Icon } from "lucide-react";
import { useMemo, useState, type ReactNode } from "react";
import { CodeEditor, type EditorProblem } from "@/components/app/CodeEditor";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import { fileTree, usersOf, type FileEntry } from "@/workflow-files";
import { outlineOf, problemLine, stepAtLine, type StepOutline } from "@/workflow-yaml";
import type { ModelOption, Validation } from "@/workflows";

const markTone = { M: "text-warn", A: "text-ok", D: "text-bad" } as const;

function Tree({ entries, selected, onSelect }: { entries: FileEntry[]; selected: string | undefined; onSelect: (path: string) => void }) {
  const folders = fileTree(entries);
  return (
    <nav aria-label="Files of .factory" className="plate min-w-0 bg-card p-3 outline -outline-offset-1 outline-line">
      <p className="field-label">Files of .factory</p>
      <ul className="mono mt-1.5 text-[12.5px] font-medium">
        {folders.map((f) => (
          <li key={f.dir}>
            {f.dir}/
            <ul className="mt-0.5 mb-1.5 pl-3.5">
              {f.files.map((e) => (
                <li key={e.path}>
                  <button type="button" onClick={() => onSelect(e.path)} aria-current={e.path === selected ? "true" : undefined}
                    className={cn("flex min-h-[30px] w-full cursor-pointer items-center gap-2 px-2 py-1 text-left hover:bg-hover pointer-coarse:min-h-11",
                      e.path === selected ? "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]" : e.greyed ? "text-muted-fg" : "text-fg", e.removed && "line-through")}
                    title={e.greyed ? `${e.path} (built in)` : e.path}>
                    <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{e.path.split("/").pop()}{e.greyed && <span className="sr-only"> · built in</span>}</span>
                    {e.mark && <span className={cn("w-3 shrink-0 text-center text-xs font-semibold", markTone[e.mark])} title={{ M: "modified", A: "added", D: "deleted" }[e.mark]} aria-label={{ M: "modified", A: "added", D: "deleted" }[e.mark]}>{e.mark}</span>}
                  </button>
                </li>
              ))}
            </ul>
          </li>
        ))}
      </ul>
      <p className="mt-2 text-[13px] leading-normal text-muted-fg">Built-in files are greyed. Edit one and it becomes the repo's own copy.</p>
    </nav>
  );
}

function Preview({ entry, entries, line }: { entry: FileEntry; entries: FileEntry[]; line: number }) {
  const result = useMemo(() => (entry.kind === "workflow" ? outlineOf(entry.content) : undefined), [entry]);
  const o = result?.outline;
  const current = o ? stepAtLine(o, line) : undefined;
  const users = entry.kind === "role" ? usersOf(entries, entry.name) : [];
  return (
    <section aria-label="Preview" className="plate min-w-0 space-y-2 bg-card p-3 outline -outline-offset-1 outline-line">
      <div><h3 className="field-label">Preview</h3><span className="text-xs text-muted-fg">{o ? "follows the cursor" : ""}</span></div>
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
    <li className={cn("border px-2.5 py-1.5", on ? "border-primary bg-primary-soft" : "border-line")} aria-current={on ? "true" : undefined}>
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
// tree of the files with M, A and D marks, a real editor with the control
// plane's problems under the lines they name, and a compact preview of the
// steps. It edits the same drafts as the visual view.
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
  const [line, setLine] = useState(1);
  const [reveal, setReveal] = useState<{ path: string; line: number; n: number } | undefined>();
  const entry = entries.find((e) => e.path === selected);

  const problems = useMemo(() => {
    if (!entry) return [];
    return (validation?.problems ?? []).filter((p) => p.path === entry.path).map((p): EditorProblem => ({ line: entry.kind === "workflow" ? problemLine(entry.content, p.message) : 1, message: p.message }));
  }, [entry, validation]);
  const all = (validation?.problems ?? []).map((p) => {
    const e = entries.find((x) => x.path === p.path);
    return { ...p, line: e?.kind === "workflow" ? problemLine(e.content, p.message) : 1 };
  });
  const elsewhere = all.filter((p) => p.path !== entry?.path);
  const warnings = validation?.warnings ?? [];
  const count = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

  return (
    <div className="grid items-start gap-3.5 lg:grid-cols-[220px_minmax(0,1fr)]">
      <div className="min-w-0 space-y-3.5">
        <Tree entries={entries} selected={selected} onSelect={onSelect} />
        {entry && !entry.removed && <Preview entry={entry} entries={entries} line={line} />}
      </div>
      <div className="min-w-0 space-y-3.5">
        {!entry && <Alert>Pick a file in the tree to edit it.</Alert>}
        {entry && (
          <>
            {(entry.mark || header(entry)) && (
              <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                {header(entry)}
                {entry.mark && entry.mark !== "D" && <Button variant="outline" disabled={!writable} onClick={() => onRevert(entry.path)}>Revert this file</Button>}
              </div>
            )}
            {entry.greyed && <p className="text-[13px] text-muted-fg">Built in to Frankie. Editing it writes the repo's own copy, which then replaces it for this project.</p>}
            {entry.removed ? (
              <Alert tone="warn">This file is removed in your change. Undo the removal to edit it again.</Alert>
            ) : (
              <div role="region" aria-label={`${entry.path.split("/").pop()} editor`} className="plate min-w-0 overflow-hidden bg-card outline -outline-offset-1 outline-line">
                <div className="flex flex-wrap justify-between gap-x-3 gap-y-1 border-b border-line px-3 py-2 text-[12.5px]">
                  <span className="mono [overflow-wrap:anywhere]">{entry.path}</span>
                  <span className="flex items-center gap-1.5 text-muted-fg">
                    {checking && <Loader2Icon className="size-3.5 animate-spin" aria-label="Checking" />}
                    {count(problems.length, "error")} {"\u00b7"} {count(warnings.length, "warning")} {"\u00b7"} checked as you type
                  </span>
                </div>
                <CodeEditor key={entry.path} value={entry.content} language={entry.kind === "prompt" ? "markdown" : "yaml"} readOnly={!writable} label={`Editor of ${entry.path}`}
                  problems={problems} models={models} onCursorLine={setLine} reveal={reveal?.path === entry.path ? reveal : undefined} onChange={(text) => onEdit(entry.path, text)} />
              </div>
            )}
          </>
        )}
        <section aria-label="Problems" className="space-y-1.5">
          <p className="field-label">Problems in other files <span className="tnum">{elsewhere.length + warnings.length}</span></p>
          {elsewhere.length + warnings.length === 0 && <p className="text-[13px] text-muted-fg">{validation ? "None." : "No change yet: edit a file and it is checked as you type."}</p>}
          <ul className="space-y-1">
            {elsewhere.map((p, i) => (
              <li key={i}>
                <button type="button" onClick={() => { if (p.path) { onSelect(p.path); setReveal({ path: p.path, line: p.line, n: Date.now() }); } }}
                  className="flex w-full cursor-pointer items-start gap-2 border-l-[3px] border-bad bg-card px-2 py-1.5 text-left text-[13px] outline -outline-offset-1 outline-line focus-visible:outline-2 focus-visible:outline-ring">
                  <span className="mono shrink-0">{(p.path ?? "change").split("/").pop()}{p.path ? `:${p.line}` : ""}</span>
                  <span className="[overflow-wrap:anywhere]">{p.message}</span>
                </button>
              </li>
            ))}
            {warnings.map((w, i) => (
              <li key={`w${i}`} className="border-l-[3px] border-warn bg-card px-2 py-1.5 text-[13px] outline -outline-offset-1 outline-line [overflow-wrap:anywhere]">
                <b className="mono mr-1 text-[11.5px] tracking-[0.05em] text-warn uppercase">warning</b>{w}
              </li>
            ))}
          </ul>
        </section>
      </div>
    </div>
  );
}
