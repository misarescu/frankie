import { useQuery } from "@tanstack/react-query";
import { LockIcon } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useEditSpec } from "@/api/mutations";
import { meQuery } from "@/api/queries";
import { can, issueProject } from "@/auth";
import { WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import { formatWhen } from "@/format";
import type { IssueDetail } from "@/issues";
import { editorWords, SourceChangedError, specEditOf, type SpecEditMode } from "@/spec-edit";

// The control plane refuses a spec past this (store.MaxSpecBytes).
const MAX_SPEC_BYTES = 60000;
const encoder = new TextEncoder();

type Newer = { spec: string; updated_at: string };

// SpecEditable shows a spec with an Edit control for a member, and the editor
// in its place while editing (D153, D157). modes says which of the issue's edit
// modes this spec is: the issue page's spec is the provider's or Frankie's
// copy, the refined spec waiting for approval is the proposal. A viewer sees no
// control; a locked spec says why.
export function SpecEditable({ issue, text, modes, heading, children }: { issue: IssueDetail; text: string; modes: SpecEditMode[]; heading?: ReactNode; children: ReactNode }) {
  const me = useQuery(meQuery());
  const state = specEditOf(issue);
  const [editing, setEditing] = useState<{ base?: string } | null>(null);
  // heading is the plate's title; the Edit control sits at its right, as in the mock.
  const head = (action?: ReactNode) => (heading ? <div className="flex flex-wrap items-center justify-between gap-3">{heading}{action}</div> : action ? <div className="flex justify-end">{action}</div> : null);
  if (!can(me.data, issueProject(issue.key), "specs.edit") || (!modes.includes(state.mode) && !(state.mode === "locked" && state.reason))) return <>{head()}{children}</>;
  if (state.mode === "locked") {
    return (
      <>
        {head()}
        <p className="mt-2 flex items-start gap-2 text-xs text-muted-fg"><LockIcon className="mt-0.5 size-3 shrink-0" aria-hidden="true" /><span>{state.reason}</span></p>
        {children}
      </>
    );
  }
  if (editing) {
    return <>{head()}<SpecEditor issue={issue} mode={state.mode} initial={text} base={editing.base} onDone={() => setEditing(null)} /></>;
  }
  return (
    <>
      {head(
        <Button variant="outline" size="sm" onClick={() => setEditing({ base: issue.source_updated_at })}>
          Edit<span className="sr-only"> the spec</span>
        </Button>,
      )}
      {children}
    </>
  );
}

// SpecEditor is the textarea with save and cancel. A draft's save carries the
// provider's updated_at the page read; if the issue changed there meanwhile
// the save is refused and the newer text is shown, to take or to write over.
function SpecEditor({ issue, mode, initial, base, onDone }: { issue: IssueDetail; mode: Exclude<SpecEditMode, "locked">; initial: string; base?: string; onDone: () => void }) {
  const words = editorWords(mode);
  const [text, setText] = useState(initial);
  const [baseAt, setBaseAt] = useState(base);
  const [newer, setNewer] = useState<Newer | null>(null);
  const m = useEditSpec();
  const bytes = encoder.encode(text).length;
  const tooLong = bytes > MAX_SPEC_BYTES;
  const unchanged = text === initial;
  const save = () =>
    m.mutate({ key: issue.key, spec: text, base: mode === "source" ? baseAt : undefined }, {
      onSuccess: (reply) => {
        if (reply.warning) toast(`Saved the spec of ${issue.key}, but ${reply.warning}`, { tone: "bad", ms: 9000 });
        else toast(`Saved the spec of ${issue.key}.`);
        onDone();
      },
      onError: (e) => { if (e instanceof SourceChangedError) setNewer(e.newer); },
    });
  return (
    <div className="mt-2 space-y-3" role="group" aria-label={words.title}>
      <p className="text-xs text-muted-fg">{words.hint}</p>
      {newer && (
        <Alert tone="warn" className="flex-col">
          <div>
            <p className="font-medium">The issue changed on its source ({formatWhen(newer.updated_at)}) since you opened it.</p>
            <p className="mt-0.5 text-xs text-muted-fg">Nothing was saved. Its text now:</p>
          </div>
          <div aria-label="Newer text" className="scroll-thin max-h-56 w-full overflow-y-auto rounded-md border border-line bg-card px-3 py-2 text-[13px] whitespace-pre-wrap [overflow-wrap:anywhere]">{newer.spec || "(empty)"}</div>
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" onClick={() => { setText(newer.spec); setBaseAt(newer.updated_at); setNewer(null); m.reset(); }}>Use the newer text</Button>
            <Button size="sm" variant="outline" onClick={() => { setBaseAt(newer.updated_at); setNewer(null); m.reset(); }}>Keep mine, write over it</Button>
          </div>
        </Alert>
      )}
      <Textarea aria-label="Spec" rows={14} value={text} disabled={m.isPending} aria-invalid={tooLong || undefined}
        onChange={(e) => setText(e.target.value)} className="mono min-h-48 text-[13px]" />
      <div className="flex flex-wrap items-center gap-2">
        <Button disabled={m.isPending || !!newer || tooLong || text.trim() === "" || unchanged} onClick={save}>{words.save}</Button>
        <Button variant="outline" disabled={m.isPending} onClick={onDone}>Cancel</Button>
        {tooLong && <span className="text-xs text-bad">{bytes.toLocaleString("en-US")} of {MAX_SPEC_BYTES.toLocaleString("en-US")} bytes: shorten it.</span>}
      </div>
      {!(m.error instanceof SourceChangedError) && <WriteError error={m.error} what="save the spec" />}
    </div>
  );
}
