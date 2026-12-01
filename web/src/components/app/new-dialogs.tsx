import { useId, useState, type ReactNode } from "react";
import { ModelListbox } from "@/components/app/model-listbox";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { checkName, MINIMAL_WORKFLOW, ROLES_DIR, takenNames, WORKFLOWS_DIR, type FileEntry, type RoleMay } from "@/workflow-files";
import type { Harness, ModelCatalog } from "@/workflows";

// The platform's workflows a new one may start from, with what each does.
const STARTS: { name: string; what: string }[] = [
  { name: "default-build", what: "implement, checks, review, change request, merge" },
  { name: "bug-fix", what: "investigate, reproduce, fix, with a must-fail test" },
  { name: "build-e2e", what: "coder and e2e test writer side by side" },
];

function Choice({ name, value, checked, onChange, title, what }: { name: string; value: string; checked: boolean; onChange: () => void; title: ReactNode; what?: string }) {
  return (
    <label className={cn("flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2 text-[13px]", checked ? "border-primary bg-primary-soft" : "border-line hover:bg-muted")}>
      <input type="radio" name={name} value={value} checked={checked} onChange={onChange} className="mt-0.5 accent-[var(--primary)]" />
      <span className="min-w-0"><span className="block">{title}</span>{what && <span className="block text-xs text-muted-fg">{what}</span>}</span>
    </label>
  );
}

const selectClass = "h-9 w-full min-w-0 rounded-md border border-line bg-card px-2.5 text-[13px]";

// NewWorkflowDialog names a workflow and picks what it starts from. Nothing
// reaches the repository until the change request merges.
export function NewWorkflowDialog({ open, onOpenChange, entries, onCreate }: {
  open: boolean; onOpenChange: (open: boolean) => void; entries: FileEntry[]; onCreate: (name: string, from: string | undefined) => void;
}) {
  const id = useId();
  const [name, setName] = useState("");
  const [from, setFrom] = useState("default-build");
  const taken = takenNames(entries, "workflow");
  const error = checkName(name, taken, "workflow");
  const ready = name !== "" && !error;
  // Only the starting points this project has: a built-in it does not list is skipped.
  const starts = STARTS.filter((s) => taken.includes(s.name));
  return (
    <Dialog open={open} onOpenChange={(o) => { onOpenChange(o); if (!o) setName(""); }}>
      <DialogContent>
        <form onSubmit={(e) => { e.preventDefault(); if (ready) { onCreate(name, from === "" ? undefined : from); setName(""); } }} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>New workflow</DialogTitle>
            <DialogDescription>Added to your change. Nothing reaches the repository until the change request merges.</DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-name`} className="text-[12.5px] font-medium">Name</label>
            <Input id={`${id}-name`} value={name} className="mono" placeholder="release-check" autoComplete="off" spellCheck={false} aria-invalid={error ? true : undefined}
              onChange={(e) => setName(e.target.value.trim())} />
            {error ? <p role="alert" className="text-xs text-bad">{error}</p> : (
              <p className="text-xs text-muted-fg">Saved as <span className="mono">{WORKFLOWS_DIR}/{name || "<name>"}.yaml</span></p>
            )}
          </div>
          <fieldset className="space-y-1.5">
            <legend className="mb-1.5 text-[12.5px] font-medium">Start from</legend>
            {starts.map((s) => (
              <Choice key={s.name} name={`${id}-from`} value={s.name} checked={from === s.name} onChange={() => setFrom(s.name)}
                title={<>A copy of <span className="mono">{s.name}</span></>} what={s.what} />
            ))}
            <Choice name={`${id}-from`} value="" checked={from === ""} onChange={() => setFrom("")} title="Minimal" what={`${MINIMAL_WORKFLOW}, to build up from`} />
          </fieldset>
          <DialogFooter>
            <Button variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={!ready}>Create and edit</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

export type NewRole = { name: string; may: RoleMay; harness: string; model: string; promptFrom: string };

// NewRoleDialog creates a role: who does a step. It writes the role file and its
// prompt, which starts from a copy of another role's or from a short starter.
export function NewRoleDialog({ open, onOpenChange, entries, harnesses, defaultHarness, models, onCreate }: {
  open: boolean; onOpenChange: (open: boolean) => void; entries: FileEntry[]; harnesses: Harness[]; defaultHarness: string; models: ModelCatalog | null;
  onCreate: (r: NewRole) => void;
}) {
  const id = useId();
  const [name, setName] = useState("");
  const [may, setMay] = useState<RoleMay>("change");
  const [harness, setHarness] = useState("");
  const [model, setModel] = useState("");
  const [promptFrom, setPromptFrom] = useState("");
  const taken = takenNames(entries, "role");
  const error = checkName(name, taken, "role");
  const ready = name !== "" && !error;
  const picked = harnesses.find((h) => h.name === (harness || defaultHarness));
  const copies = ["coder", "code-reviewer", ...taken.filter((r) => r !== "coder" && r !== "code-reviewer")].filter((r) => taken.includes(r));
  const reset = () => { setName(""); setModel(""); setHarness(""); setPromptFrom(""); setMay("change"); };
  return (
    <Dialog open={open} onOpenChange={(o) => { onOpenChange(o); if (!o) reset(); }}>
      <DialogContent>
        <form onSubmit={(e) => { e.preventDefault(); if (ready) { onCreate({ name, may, harness, model, promptFrom }); reset(); } }} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>New role</DialogTitle>
            <DialogDescription>A role is who does a step: its prompt, what it may touch, and its default harness and model.</DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-name`} className="text-[12.5px] font-medium">Name</label>
            <Input id={`${id}-name`} value={name} className="mono" placeholder="release-checker" autoComplete="off" spellCheck={false} aria-invalid={error ? true : undefined}
              onChange={(e) => setName(e.target.value.trim())} />
            {error ? <p role="alert" className="text-xs text-bad">{error}</p> : (
              <p className="text-xs text-muted-fg">Saved as <span className="mono">{ROLES_DIR}/{name || "<name>"}.yaml</span> with its prompt in <span className="mono">prompts/{name || "<name>"}.md</span></p>
            )}
          </div>
          <fieldset className="space-y-1.5">
            <legend className="mb-1.5 text-[12.5px] font-medium">It may</legend>
            <Choice name={`${id}-may`} value="change" checked={may === "change"} onChange={() => setMay("change")} title="Change code" what="edits files, runs any command, pushes its branch" />
            <Choice name={`${id}-may`} value="read" checked={may === "read"} onChange={() => setMay("read")} title="Only read" what="reviews and reports a verdict" />
          </fieldset>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-harness`} className="text-[12.5px] font-medium">Harness</label>
            <select id={`${id}-harness`} className={selectClass} value={harness} onChange={(e) => { setHarness(e.target.value); setModel(""); }}>
              <option value="">Platform default ({defaultHarness})</option>
              {harnesses.filter((h) => h.available && h.name !== defaultHarness).map((h) => <option key={h.name} value={h.name}>{h.name}</option>)}
            </select>
          </div>
          <ModelListbox models={models} harness={picked} value={model} disabled={false} label="Model" defaultLabel="the platform's" onChange={setModel} />
          <div className="space-y-1.5">
            <label htmlFor={`${id}-prompt`} className="text-[12.5px] font-medium">Prompt starts from</label>
            <select id={`${id}-prompt`} className={selectClass} value={promptFrom} onChange={(e) => setPromptFrom(e.target.value)}>
              <option value="">A short starter</option>
              {copies.map((r) => <option key={r} value={r}>A copy of {r}</option>)}
            </select>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => onOpenChange(false)}>Cancel</Button>
            <Button type="submit" disabled={!ready}>Create and edit</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
