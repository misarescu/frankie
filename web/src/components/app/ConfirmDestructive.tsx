import { useState } from "react";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { confirmationMatches, type Confirmation } from "@/connections";

/**
 * A destructive action's confirmation (D181): says exactly what is affected,
 * asks to type a name when the loss is real, offers no confirm button for an
 * action the server refuses.
 */
export function ConfirmDestructive({ confirmation, pending, onConfirm, onCancel }: {
  confirmation: Confirmation | null;
  pending?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const [typed, setTyped] = useState("");
  const c = confirmation;
  return (
    <AlertDialog open={c !== null} onOpenChange={(open) => { if (!open) { setTyped(""); onCancel(); } }}>
      <AlertDialogContent data-testid="confirm-destructive">
        <AlertDialogHeader>
          <AlertDialogTitle>{c?.title}</AlertDialogTitle>
          <AlertDialogDescription asChild>
            <div className="space-y-2">
              {c?.lines.map((line) => <p key={line}>{line}</p>)}
            </div>
          </AlertDialogDescription>
        </AlertDialogHeader>
        {c?.typeToConfirm && (
          <label className="block space-y-1 text-[13px]">
            <span>Type <span className="font-mono font-medium">{c.typeToConfirm}</span> to confirm</span>
            <Input value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" data-testid="confirm-typed" />
          </label>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel onClick={() => setTyped("")}>{c?.blocked ? "Close" : "Cancel"}</AlertDialogCancel>
          {c && !c.blocked && (
            <Button
              variant="destructive"
              disabled={pending || !confirmationMatches(c.typeToConfirm, typed)}
              data-testid="confirm-action"
              onClick={() => { setTyped(""); onConfirm(); }}
            >
              {c.confirmLabel}
            </Button>
          )}
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
