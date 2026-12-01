import { useId, useState } from "react";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import type { NewStep } from "@/workflow-yaml";

const selectClass = "h-9 w-full min-w-0 rounded-md border border-line bg-card px-2.5 text-[13px]";

type Kind = "agent" | "command-gate" | "human-gate";

// AddStepPanel asks what kind of step to add to the flow, and where it goes is the
// page's business: after the selected step, before the actions that end a run.
export function AddStepPanel({ roles, defaultRole, loopTo, onAdd, onCancel }: {
  roles: string[]; defaultRole: string; loopTo: string | undefined; onAdd: (s: NewStep) => void; onCancel: () => void;
}) {
  const id = useId();
  const [kind, setKind] = useState<Kind>("agent");
  const [role, setRole] = useState(roles.includes(defaultRole) ? defaultRole : roles[0] ?? "");
  const [run, setRun] = useState("mise run lint\nmise run test");
  const commands = run.split("\n").map((l) => l.trim()).filter(Boolean);
  const ready = kind === "agent" ? role !== "" : kind === "command-gate" ? commands.length > 0 : true;
  const choice = (value: Kind, title: string, what: string) => (
    <label className={`flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2 text-[13px] ${kind === value ? "border-primary bg-primary-soft" : "border-line hover:bg-muted"}`}>
      <input type="radio" name={`${id}-kind`} checked={kind === value} onChange={() => setKind(value)} className="mt-0.5 accent-[var(--primary)]" />
      <span><span className="block">{title}</span><span className="block text-xs text-muted-fg">{what}</span></span>
    </label>
  );
  return (
    <section aria-label="Add a step" className="min-w-0 space-y-4">
      <h2 className="text-[17px] font-semibold">Add a step</h2>
      <fieldset className="space-y-1.5">
        <legend className="sr-only">Kind of step</legend>
        {choice("agent", "Agent step", "a role does the work on the branch")}
        {choice("command-gate", "Command gate", "commands that must pass, re-run in a fresh pod")}
        {choice("human-gate", "Human gate", "a person decides in the approvals inbox")}
      </fieldset>
      {kind === "agent" && (
        <div className="space-y-1.5">
          <label htmlFor={`${id}-role`} className="block text-[12.5px] font-medium">Role</label>
          <select id={`${id}-role`} className={selectClass} value={role} onChange={(e) => setRole(e.target.value)}>
            {roles.map((r) => <option key={r} value={r}>{r}</option>)}
          </select>
        </div>
      )}
      {kind === "command-gate" && (
        <div className="space-y-1.5">
          <label htmlFor={`${id}-run`} className="block text-[12.5px] font-medium">Commands</label>
          <Textarea id={`${id}-run`} rows={3} value={run} spellCheck={false} className="mono text-xs leading-5" onChange={(e) => setRun(e.target.value)} />
          {loopTo && <p className="text-xs text-muted-fg">A failure goes back to <span className="mono">{loopTo}</span>, up to 3 times.</p>}
        </div>
      )}
      <div className="flex gap-2">
        <Button disabled={!ready} onClick={() => onAdd(kind === "agent" ? { kind, role } : kind === "command-gate" ? { kind, run: commands, goto: loopTo } : { kind })}>Add step</Button>
        <Button variant="outline" onClick={onCancel}>Cancel</Button>
      </div>
    </section>
  );
}

// AddBranchPanel adds a reviewer, an agent step, to a parallel group.
export function AddBranchPanel({ group, roles, defaultRole, onAdd, onCancel }: {
  group: string; roles: string[]; defaultRole: string; onAdd: (role: string) => void; onCancel: () => void;
}) {
  const id = useId();
  const [role, setRole] = useState(roles.includes(defaultRole) ? defaultRole : roles[0] ?? "");
  return (
    <section aria-label="Add a reviewer" className="min-w-0 space-y-4">
      <div><p className="text-xs text-muted-fg">Parallel group <span className="mono">{group}</span></p><h2 className="text-[17px] font-semibold">Add a reviewer</h2></div>
      <div className="space-y-1.5">
        <label htmlFor={`${id}-role`} className="block text-[12.5px] font-medium">Role</label>
        <select id={`${id}-role`} className={selectClass} value={role} onChange={(e) => setRole(e.target.value)}>
          {roles.map((r) => <option key={r} value={r}>{r}</option>)}
        </select>
        <p className="text-xs text-muted-fg">It runs beside the others at the same time. Give it its own harness and model once it is in the flow.</p>
      </div>
      <div className="flex gap-2">
        <Button disabled={role === ""} onClick={() => onAdd(role)}>Add reviewer</Button>
        <Button variant="outline" onClick={onCancel}>Cancel</Button>
      </div>
    </section>
  );
}
