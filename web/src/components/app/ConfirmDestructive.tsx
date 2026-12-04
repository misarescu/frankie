import { useState } from "react";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { useWindows } from "@/components/app/windows";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { confirmationMatches, type Confirmation } from "@/connections";

/**
 * A destructive action's confirmation (D181): says exactly what is affected,
 * asks to type a name when the loss is real, offers no confirm button for an
 * action the server refuses.
 */
export function ConfirmDestructive({ confirmation: c, onConfirm, onCancel }: {
  confirmation: Confirmation;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const [typed, setTyped] = useState("");
  return (
    <AlertDialog open onOpenChange={(open) => { if (!open) onCancel(); }}>
      <AlertDialogContent data-testid="confirm-destructive">
        <AlertDialogHeader>
          <AlertDialogTitle>{c.title}</AlertDialogTitle>
          <AlertDialogDescription asChild>
            <div className="space-y-2">
              {c.lines.map((line) => <p key={line}>{line}</p>)}
            </div>
          </AlertDialogDescription>
        </AlertDialogHeader>
        {c.typeToConfirm && (
          <label className="block space-y-1 text-[13px]">
            <span>Type <span className="font-mono font-medium">{c.typeToConfirm}</span> to confirm</span>
            <Input value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" data-testid="confirm-typed" />
          </label>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel>{c.blocked ? "Close" : "Cancel"}</AlertDialogCancel>
          {!c.blocked && (
            <Button
              variant="destructive"
              disabled={!confirmationMatches(c.typeToConfirm, typed)}
              data-testid="confirm-action"
              onClick={onConfirm}
            >
              {c.confirmLabel}
            </Button>
          )}
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

// useConfirm asks in a window (D229) before run; the window closes as run
// starts, so its result shows on the page.
export function useConfirm(): (confirmation: Confirmation, run: () => void) => void {
  const windows = useWindows();
  return (confirmation, run) => windows.open(`confirm ${confirmation.title}`, (close) => (
    <ConfirmDestructive confirmation={confirmation} onCancel={close} onConfirm={() => { close(); run(); }} />
  ));
}
