import { DownloadIcon, FileTextIcon, ImageOffIcon } from "lucide-react";
import { useState } from "react";
import { useWindows } from "@/components/app/windows";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { evidenceAnchor, fileSize, isImage, type Evidence } from "@/verify";

const kindWord: Record<Evidence["kind"], string> = { screenshot: "screenshot", response: "response", log: "log", other: "file" };

// useOpenEvidence opens a picture in a window of its own (D229): several can
// be open side by side, to compare a failing page with the one before it.
export function useOpenEvidence(): (e: Evidence) => void {
  const windows = useWindows();
  return (e) => windows.open(`evidence ${e.id}`, (close) => <EvidenceWindow evidence={e} close={close} />);
}

function EvidenceWindow({ evidence: e, close }: { evidence: Evidence; close: () => void }) {
  const [failed, setFailed] = useState(false);
  return (
    <Dialog open onOpenChange={(o) => { if (!o) close(); }}>
      <DialogContent className="w-[min(980px,calc(100%-24px))]">
        <DialogHeader>
          <DialogTitle>{e.caption || `Evidence ${e.id.slice(-8)}`}</DialogTitle>
          <DialogDescription>{kindWord[e.kind]}, {fileSize(e.size_bytes)}</DialogDescription>
        </DialogHeader>
        {failed ? <Missing /> : (
          <img src={e.url} alt={e.caption || "Evidence"} onError={() => setFailed(true)} className="max-h-[70dvh] w-full border border-line bg-muted object-contain" />
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <Button asChild variant="outline" size="sm"><a href={e.url} download><DownloadIcon className="size-3.5" />Download</a></Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}

function Missing() {
  return (
    <div role="status" className="grid min-h-24 place-items-center gap-1 bg-muted px-3 py-6 text-center text-xs text-muted-fg">
      <ImageOffIcon className="size-5" />
      The picture could not be loaded. It may not be saved, or Frankie keeps no evidence store.
    </div>
  );
}

// EvidenceThumb is a picture a finding cites; a click opens it large.
export function EvidenceThumb({ evidence: e }: { evidence: Evidence }) {
  const open = useOpenEvidence();
  const [failed, setFailed] = useState(false);
  if (!isImage(e)) {
    return (
      <Button asChild variant="outline" size="sm"><a href={e.url} download><FileTextIcon className="size-3.5" />{e.caption || kindWord[e.kind]}</a></Button>
    );
  }
  return (
    <button type="button" onClick={() => open(e)} aria-label={`Open ${e.caption || "the picture"}`} title={e.caption || undefined}
      className="block size-20 cursor-zoom-in overflow-hidden border border-edge bg-muted hover:border-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
      {failed
        ? <span className="grid size-full place-items-center text-muted-fg"><ImageOffIcon className="size-4" /></span>
        : <img src={e.url} alt="" loading="lazy" onError={() => setFailed(true)} className="size-full object-cover object-top" />}
    </button>
  );
}

// EvidenceGallery is everything a run saved: pictures inline, other files to
// download, each with its caption and a fragment URL (#evidence-<id>) that
// scrolls to it and marks it.
export function EvidenceGallery({ evidence }: { evidence: Evidence[] }) {
  const open = useOpenEvidence();
  return (
    <ul className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
      {evidence.map((e) => (
        <li key={e.id} id={evidenceAnchor(e.id)} className="min-w-0 scroll-mt-20 target:outline-2 target:outline-offset-2 target:outline-accent">
          <Card className="flex h-full flex-col overflow-hidden">
            {isImage(e) ? <GalleryImage evidence={e} onOpen={() => open(e)} /> : (
              <div className="flex items-center gap-2 border-b border-line bg-muted px-3 py-5 text-muted-fg">
                <FileTextIcon className="size-5 shrink-0" />
                <span className="mono text-xs [overflow-wrap:anywhere]">{e.content_type || "file"}</span>
              </div>
            )}
            <div className="flex flex-1 flex-col gap-1.5 px-3 py-2.5 text-[13px]">
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone="outline">{kindWord[e.kind]}</Badge>
                <span className="tnum text-xs text-muted-fg">{fileSize(e.size_bytes)}</span>
              </div>
              <p className="min-w-0 [overflow-wrap:anywhere]">{e.caption || <span className="text-muted-fg">No caption</span>}</p>
              <div className="mt-auto pt-1">
                <a href={e.url} download className="inline-flex items-center gap-1 text-xs text-primary hover:underline"><DownloadIcon className="size-3.5" />Download</a>
              </div>
            </div>
          </Card>
        </li>
      ))}
    </ul>
  );
}

function GalleryImage({ evidence: e, onOpen }: { evidence: Evidence; onOpen: () => void }) {
  const [failed, setFailed] = useState(false);
  if (failed) return <Missing />;
  return (
    <button type="button" onClick={onOpen} aria-label={`Open ${e.caption || "the picture"} large`}
      className="block h-44 w-full cursor-zoom-in overflow-hidden border-b border-line bg-muted focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent">
      <img src={e.url} alt={e.caption || "Evidence"} loading="lazy" onError={() => setFailed(true)} className="size-full object-cover object-top" />
    </button>
  );
}
