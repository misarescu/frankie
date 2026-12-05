import { Rail } from "@/components/ui/progress";
import { progress } from "@/issues";
import { rail } from "@/status";

// IssueProgress shows how far a parent is: its finished leaves (merged,
// released or canceled) of all, on a progress rail that moves with them.
export function IssueProgress({ statuses }: { statuses: string[] }) {
  const p = progress(statuses);
  const done = p.merged + p.canceled;
  const r = rail(statuses);
  return (
    <div className="flex items-center gap-2" title={`${done} of ${p.total} done${p.canceled ? `, ${p.canceled} canceled` : ""}`}>
      <Rail className="w-16 shrink-0" value={r.value} state={r.state} label={`${done} of ${p.total} done`} />
      <span className="tnum mono text-xs text-muted-fg">{done}/{p.total}</span>
    </div>
  );
}
