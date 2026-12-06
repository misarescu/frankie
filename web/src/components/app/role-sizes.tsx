import { useQuery } from "@tanstack/react-query";
import { useSetRoleSize } from "@/api/mutations";
import { roleSizesQuery } from "@/api/queries";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Note, PlateHead } from "@/components/app/plate";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { toast } from "@/components/ui/toast";
import { rowNote, sameSize, sizeText, type RoleSizeRow } from "@/sizes";

// RoleSizesCard is where a project sizes the pods its agent steps run in, per
// role (M21, D276): the size set, the one recent runs suggest from the CPU and
// memory their steps used, and how many steps that rests on. A person with the
// project's settings applies the suggestion or goes back to the platform's
// default; the server holds a size to the platform's cap. A run takes the sizes
// as it starts.
export function RoleSizesCard({ project, writable }: { project: string; writable: boolean }) {
  const sizes = useQuery(roleSizesQuery(project));
  const set = useSetRoleSize();
  const busy = set.isPending;

  return (
    <Card role="region" aria-label="Sizes by role">
      <PlateHead title="Sizes by role" />
      <CardContent className="space-y-2.5">
        {sizes.isPending ? <LoadingState rows={2} />
          : sizes.isError && !sizes.data ? <ErrorState what="the sizes" error={sizes.error} onRetry={() => void sizes.refetch()} />
          : sizes.data.roles.length === 0 ? (
            <p className="text-[13px] text-muted-fg">No role has finished a measured step yet, and none has a size set. Sizes are suggested from the CPU and memory steps use.</p>
          ) : (
            <ul className="divide-y divide-line border border-line" aria-label="Sizes by role">
              {sizes.data.roles.map((r) => (
                <li key={r.role}>
                  <Row row={r} minSamples={sizes.data.minSamples} writable={writable} busy={busy}
                    apply={() => set.mutate({ project, role: r.role, size: r.suggested }, { onSuccess: () => toast(`Size of ${r.role} saved.`) })}
                    reset={() => set.mutate({ project, role: r.role, size: null }, { onSuccess: () => toast(`${r.role} is back to the default size.`) })} />
                </li>
              ))}
            </ul>
          )}
        <WriteError error={set.error} what="change the size" />
        <Note>
          {sizes.data?.cap.cpu || sizes.data?.cap.memory
            ? `The platform caps a pod at ${sizes.data.cap.cpu || "its default"} CPU and ${sizes.data.cap.memory || "its default"} of memory. `
            : ""}
          A role with no size set runs in the platform&apos;s default for its kind of step. A run takes the sizes as it starts.
          {!writable && " Your role does not include editing the project settings."}
        </Note>
      </CardContent>
    </Card>
  );
}

function Row({ row: r, minSamples, writable, busy, apply, reset }: {
  row: RoleSizeRow; minSamples: number; writable: boolean; busy: boolean; apply: () => void; reset: () => void;
}) {
  const applied = sameSize(r.current, r.suggested);
  return (
    <div className="grid gap-1.5 px-3 py-2 text-[13px]">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="mono font-medium [overflow-wrap:anywhere]">{r.role}</span>
        <span className="text-xs text-muted-fg">{r.samples} {r.samples === 1 ? "sample" : "samples"}</span>
        {writable && (
          <span className="ml-auto flex items-center gap-2">
            <Button size="sm" variant="outline" aria-label={`Apply the suggested size to ${r.role}`} disabled={busy || r.suggested === null || applied} onClick={apply}>
              Apply
            </Button>
            <Button size="sm" variant="ghost" aria-label={`Reset ${r.role} to the default size`} disabled={busy || r.current === null} onClick={reset}>
              Reset
            </Button>
          </span>
        )}
      </div>
      <dl className="grid gap-x-3 gap-y-0.5 text-[12.5px] sm:grid-cols-[6rem_1fr]">
        <dt className="text-muted-fg">Current</dt>
        <dd>{r.current ? sizeText(r.current) : "Platform default"}</dd>
        <dt className="text-muted-fg">Suggested</dt>
        <dd>{r.suggested ? sizeText(r.suggested) : "None yet"}</dd>
      </dl>
      <p className="text-xs text-muted-fg">{rowNote(r, minSamples)}</p>
    </div>
  );
}
