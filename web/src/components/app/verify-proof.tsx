import { DownloadIcon, FileTextIcon, ImageOffIcon } from "lucide-react";
import { useState, type ReactNode } from "react";
import { IssueLink } from "@/components/app/IssueLink";
import { useWindows } from "@/components/app/windows";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { paths } from "@/paths";
import { statusTone } from "@/status";
import { evidenceAnchor, proofEvidenceHref, proofEvidenceURL, proofIsImage, proofStatus, proofWords, type Proof, type ProofEvidence, type ProofStatus, type VerifyChange } from "@/verify";

const kindWord: Record<ProofEvidence["kind"], string> = { screenshot: "screenshot", response: "response", log: "log", other: "file" };

// ProofBadge is how one release issue's proof reads (D286): verified, failed,
// inconclusive, not verifiable, or not verified before any run proved it.
export function ProofBadge({ status }: { status: ProofStatus }) {
  return <Badge tone={statusTone(status)}>{proofWords(status)}</Badge>;
}

// ProofCard shows one release issue's proof (D286): its status, the notes the
// verifier left, the steps it walked, and the evidence it cites with a
// `#evidence-<id>` link to the run. A missing proof reads "not verified".
export function ProofCard({ proof, runID, empty }: {
  proof: Proof | null | undefined;
  // Where the proof's run page is; defaults to the proof's own run.
  runID?: string;
  empty?: string;
}) {
  const status = proofStatus(proof);
  if (!proof || status === "not-verified") {
    return <p className="text-[13px] text-muted-fg">{empty ?? "No Verify run proved this issue on a stage yet."}</p>;
  }
  const run = runID ?? proof.verify_run_id;
  const steps = proof.steps ?? [];
  return (
    <div className="space-y-2 text-[13px]">
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
        <ProofBadge status={status} />
        <a href={paths.verifyRun(run)} className="link text-xs">Verify run</a>
        {proof.release_version && <span className="text-xs text-muted-fg">on release <span className="mono">{proof.release_version}</span></span>}
      </div>
      {proof.notes && <p className="m-0 [overflow-wrap:anywhere]">{proof.notes}</p>}
      {steps.length > 0 && (
        <ol className="m-0 list-decimal space-y-0.5 pl-5 [overflow-wrap:anywhere]">{steps.map((s, i) => <li key={i}>{s}</li>)}</ol>
      )}
      {proof.evidence.length > 0 && (
        <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Evidence">
          {proof.evidence.map((e) => <ProofEvidenceThumb key={e.id} evidence={e} runID={run} />)}
        </div>
      )}
    </div>
  );
}

// Proofs is the run page's list of the issues a Verify run proved (D286), one
// card per release issue, each with the steps the verifier walked.
export function Proofs({ changes, runID }: { changes: VerifyChange[]; runID: string }) {
  if (changes.length === 0) return null;
  return (
    <section aria-label="Issues proved" className="space-y-3">
      <h2 className="display text-[14px]">Issues proved <span className="tnum text-xs font-normal text-muted-fg">{changes.length}</span></h2>
      <ul className="space-y-3">
        {changes.map((c) => (
          <li key={c.issue}>
            <Card aria-label={c.issue} className="space-y-2 px-4 py-3 text-[13px]">
              <h3 className="flex flex-wrap items-center gap-x-2 text-[14px] font-semibold"><IssueLink issueKey={c.issue} /><ProofBadge status={c.status} /></h3>
              <ProofBody>
                {c.notes && <p className="m-0 [overflow-wrap:anywhere]">{c.notes}</p>}
                {c.steps.length > 0 && <ol className="m-0 list-decimal space-y-0.5 pl-5 [overflow-wrap:anywhere]">{c.steps.map((s, i) => <li key={i}>{s}</li>)}</ol>}
                {c.evidence.length > 0 && (
                  <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Evidence">
                    {c.evidence.map((e) => <ProofEvidenceThumb key={e.id} evidence={e} runID={runID} />)}
                  </div>
                )}
              </ProofBody>
            </Card>
          </li>
        ))}
      </ul>
    </section>
  );
}

function ProofBody({ children }: { children: ReactNode }) {
  return <div className="space-y-2 text-[13px]">{children}</div>;
}

// ProofEvidenceLink is the `#evidence-<id>` anchor that scrolls the run page to
// the piece of evidence (D249, D252).
function ProofEvidenceLink({ runID, id }: { runID: string; id: string }) {
  return (
    <a href={proofEvidenceHref(runID, id)} className="link mono text-[11px] [overflow-wrap:anywhere]" title="Open this evidence on its Verify run">
      #{evidenceAnchor(id)}
    </a>
  );
}

// ProofEvidenceThumb is one piece of evidence a proof cites: a screenshot opens
// in a window as findings do (D229), a file downloads, and beside it a
// `#evidence-<id>` link opens the run's evidence.
function ProofEvidenceThumb({ evidence: e, runID }: { evidence: ProofEvidence; runID?: string }) {
  const open = useOpenProofEvidence();
  const [failed, setFailed] = useState(false);
  const href = runID ? proofEvidenceHref(runID, e.id) : undefined;
  if (!proofIsImage(e)) {
    return (
      <span className="inline-flex min-w-0 items-center gap-x-1.5">
        <Button asChild variant="outline" size="sm">
          <a href={proofEvidenceURL(e.id)} download><FileTextIcon className="size-3.5" />{e.caption || kindWord[e.kind]}</a>
        </Button>
        {runID && <ProofEvidenceLink runID={runID} id={e.id} />}
      </span>
    );
  }
  return (
    <span className="inline-flex min-w-0 items-center gap-x-1.5">
      <button type="button" onClick={() => open(e)} aria-label={`Open ${e.caption || "the picture"}`} title={e.caption || undefined}
        className="block size-20 cursor-zoom-in overflow-hidden border border-edge bg-muted hover:border-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
        {failed
          ? <span className="grid size-full place-items-center text-muted-fg"><ImageOffIcon className="size-4" /></span>
          : <img src={proofEvidenceURL(e.id)} alt="" loading="lazy" onError={() => setFailed(true)} className="size-full object-cover object-top" />}
      </button>
      {runID && <ProofEvidenceLink runID={runID} id={e.id} />}
    </span>
  );
}

// useOpenProofEvidence opens a proof's picture in a window of its own (D229).
function useOpenProofEvidence(): (e: ProofEvidence) => void {
  const windows = useWindows();
  return (e) => windows.open(`proof evidence ${e.id}`, (close) => <ProofEvidenceWindow evidence={e} close={close} />);
}

function ProofEvidenceWindow({ evidence: e, close }: { evidence: ProofEvidence; close: () => void }) {
  const [failed, setFailed] = useState(false);
  const url = proofEvidenceURL(e.id);
  return (
    <Dialog open onOpenChange={(o) => { if (!o) close(); }}>
      <DialogContent className="w-[min(980px,calc(100%-24px))]">
        <DialogHeader>
          <DialogTitle>{e.caption || `Evidence ${e.id.slice(-8)}`}</DialogTitle>
          <DialogDescription>{kindWord[e.kind]}</DialogDescription>
        </DialogHeader>
        {failed ? <ProofMissing /> : <img src={url} alt={e.caption || "Evidence"} onError={() => setFailed(true)} className="max-h-[70dvh] w-full border border-line bg-muted object-contain" />}
        <div className="flex flex-wrap justify-end gap-2">
          <Button asChild variant="outline" size="sm"><a href={url} download><DownloadIcon className="size-3.5" />Download</a></Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}

function ProofMissing() {
  return (
    <div role="status" className="grid min-h-24 place-items-center gap-1 bg-muted px-3 py-6 text-center text-xs text-muted-fg">
      <ImageOffIcon className="size-5" />
      The picture could not be loaded. It may not be saved, or Frankie keeps no evidence store.
    </div>
  );
}
