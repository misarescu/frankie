import { ExternalLinkIcon, Undo2Icon } from "lucide-react";
import { useId, useState } from "react";
import { useRevertIssue } from "@/api/mutations";
import { IssueLink } from "@/components/app/IssueLink";
import { WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { formatWhen, shortSHA } from "@/format";
import { mergedState, revertNote, type MergedChange } from "@/mergequeue";

// MAX_REVERT_REASON is what the control plane takes as a revert's reason (D228).
const MAX_REVERT_REASON = 2000;

// QueueMerged lists the change requests the queue merged last (D228), each
// with its state and, for a person who decides change gates, a Revert that
// opens a change request taking it back out. One that cannot be reverted from
// Frankie says why.
export function QueueMerged({ merged, base, canRevert }: { merged: MergedChange[]; base?: string; canRevert: boolean }) {
  const [reverting, setReverting] = useState<MergedChange | null>(null);
  const [done, setDone] = useState<string | null>(null);
  if (merged.length === 0) return null;
  const action = (m: MergedChange) => {
    if (!canRevert || m.status !== "merged") return null;
    if (m.revert_refusal) return <span className="text-xs text-muted-fg">{m.revert_refusal}</span>;
    return (
      <Button size="sm" variant="destructive" onClick={() => { setDone(null); setReverting(m); }} aria-label={`Revert ${m.issue_key}`}>
        <Undo2Icon className="size-3" />Revert
      </Button>
    );
  };
  return (
    <section aria-labelledby="queue-merged" className="space-y-2">
      <h2 id="queue-merged" className="display text-base">Recently merged</h2>
      {done && <Alert tone="ok"><div className="min-w-0 flex-1 [overflow-wrap:anywhere]">{done}</div><Button variant="ghost" size="sm" onClick={() => setDone(null)}>Dismiss</Button></Alert>}
      <Card className="hidden overflow-hidden md:block">
        <Table aria-label="Recently merged">
          <TableHeader>
            <TableRow>
              <TableHead>Issue</TableHead>
              <TableHead>Change request</TableHead>
              <TableHead>Merged</TableHead>
              <TableHead>State</TableHead>
              <TableHead className="text-right"><span className="sr-only">Actions</span></TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {merged.map((m) => {
              const st = mergedState(m);
              return (
                <TableRow key={`${m.repo}#${m.number}`}>
                  <TableCell><IssueLink issueKey={m.issue_key} title={m.issue_title} className="[overflow-wrap:anywhere]" /></TableCell>
                  <TableCell>
                    <a href={m.url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline">#{m.number}<ExternalLinkIcon className="size-3" /><span className="sr-only">(opens in a new tab)</span></a>
                    {m.merge_sha && <div className="mono text-xs text-muted-fg" title={m.merge_sha}>{shortSHA(m.merge_sha)}</div>}
                  </TableCell>
                  <TableCell className="text-xs whitespace-nowrap text-muted-fg">{m.merged_at ? <time dateTime={m.merged_at}>{formatWhen(m.merged_at)}</time> : "-"}</TableCell>
                  <TableCell><Badge tone={st.tone}>{st.label}</Badge></TableCell>
                  <TableCell className="max-w-[280px] text-right">{action(m)}</TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </Card>
      <ul className="space-y-2 md:hidden" aria-label="Recently merged">
        {merged.map((m) => {
          const st = mergedState(m);
          return (
            <li key={`${m.repo}#${m.number}`}>
              <Card className="space-y-1.5 px-3 py-2.5">
                <IssueLink issueKey={m.issue_key} title={m.issue_title} className="[overflow-wrap:anywhere]" />
                <div className="flex flex-wrap items-center gap-2 text-xs text-muted-fg">
                  <a href={m.url} target="_blank" rel="noreferrer" className="text-primary hover:underline">#{m.number}</a>
                  {m.merged_at && <time dateTime={m.merged_at}>{formatWhen(m.merged_at)}</time>}
                  <Badge tone={st.tone}>{st.label}</Badge>
                </div>
                {action(m)}
              </Card>
            </li>
          );
        })}
      </ul>
      {reverting && (
        <RevertDialog
          change={reverting}
          base={base}
          onClose={() => setReverting(null)}
          onDone={(text) => { setReverting(null); setDone(text); }}
        />
      )}
    </section>
  );
}

// RevertDialog asks why a merged change is reverted (D228); the reason ends the
// revert's change request text.
function RevertDialog({ change: m, base, onClose, onDone }: { change: MergedChange; base?: string; onClose: () => void; onDone: (text: string) => void }) {
  const id = useId();
  const revert = useRevertIssue();
  const [reason, setReason] = useState("");
  const tooLong = reason.length > MAX_REVERT_REASON;
  const submit = () => {
    if (reason.trim() === "" || tooLong) return;
    revert.mutate({ key: m.issue_key, reason }, {
      onSuccess: () => onDone(`Reverting ${m.issue_key}: Frankie opens a change request that takes #${m.number} back out, and it joins the merge queue.`),
    });
  };
  return (
    <Dialog open onOpenChange={(o) => { if (!o && !revert.isPending) onClose(); }}>
      <DialogContent>
        <form onSubmit={(e) => { e.preventDefault(); submit(); }} className="grid gap-3">
          <DialogHeader>
            <DialogTitle>Revert {m.issue_key}?</DialogTitle>
            <DialogDescription>{revertNote(m, base)}</DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5 px-0.5">
            <label htmlFor={`${id}-reason`} className="text-[12.5px] font-medium">Why revert it? <span className="font-normal text-muted-fg">(posted on the change request)</span></label>
            <Textarea id={`${id}-reason`} rows={3} value={reason} disabled={revert.isPending} aria-invalid={tooLong ? true : undefined}
              onChange={(e) => setReason(e.target.value)} />
            {tooLong && <p role="alert" className="text-xs text-bad">The reason is longer than {MAX_REVERT_REASON} characters.</p>}
          </div>
          <WriteError error={revert.error} what="start the revert" />
          <DialogFooter>
            <Button type="button" variant="outline" disabled={revert.isPending} onClick={onClose}>Keep it</Button>
            <Button type="submit" variant="destructive" disabled={revert.isPending || reason.trim() === "" || tooLong}>
              <Undo2Icon className="size-3.5" />{revert.isPending ? "Opening the revert..." : "Open revert"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
