import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useAbort, useSteer } from "@/api/mutations";
import { meQuery } from "@/api/queries";
import { can, issueProject } from "@/auth";
import { WriteError } from "@/components/app/states";
import { Button } from "@/components/ui/button";
import { Card, CardTitle } from "@/components/ui/card";
import { Divider } from "@/components/ui/divider";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import { cn } from "@/lib/utils";
import { stepName, type Step } from "@/steps";

// Intervene is the Steer plate of the run page (D52): a steer reaches the
// running agent at its next model call without stopping it; an abort stops the
// session and fails the run with the person's reason, which is required.
export function Intervene({ step, issueKey, className }: { step: Step; issueKey?: string; className?: string }) {
  const id = useId();
  const me = useQuery(meQuery());
  const [text, setText] = useState("");
  const [reason, setReason] = useState("");
  const steer = useSteer();
  const abort = useAbort();
  const name = stepName(step);
  if (!can(me.data, issueProject(issueKey), "agents.interact")) return null;
  const busy = steer.isPending || abort.isPending;
  return (
    <Card className={cn("px-[13px] py-3", className)} aria-labelledby={`${id}-title`}>
      <CardTitle id={`${id}-title`} className="text-[15px]">Steer</CardTitle>
      <div className="mt-2 grid gap-1">
        <label htmlFor={`${id}-steer`} className="field-label">Message to the {step.role ?? name}</label>
        <Textarea id={`${id}-steer`} rows={3} maxLength={8000} placeholder="Check the error text against the failing test before you push"
          value={text} disabled={busy} onChange={(e) => { setText(e.target.value); steer.reset(); }} />
      </div>
      <div className="mt-2.5 flex flex-wrap items-center gap-2">
        <Button disabled={busy || text.trim() === ""}
          onClick={() => steer.mutate({ stepID: step.id, text }, { onSuccess: () => { setText(""); toast(`Steer sent to ${name}.`); } })}>
          Send
        </Button>
      </div>
      <p className="mt-2 text-[12.5px] text-muted-fg">The agent gets it at its next model call.</p>
      <WriteError error={steer.error} what="steer" className="mt-2" />
      <Divider />
      <div className="grid gap-1">
        <label htmlFor={`${id}-reason`} className="field-label">Reason to abort the step (required; it goes in the run's failure)</label>
        <Textarea id={`${id}-reason`} rows={2} maxLength={4000} placeholder="Wrong approach: register the PNG decoder instead"
          value={reason} disabled={busy} onChange={(e) => { setReason(e.target.value); abort.reset(); }} />
      </div>
      <div className="mt-2.5 flex flex-wrap items-center gap-2">
        <Button variant="destructive" disabled={busy || reason.trim() === ""}
          onClick={() => abort.mutate({ stepID: step.id, reason }, { onSuccess: () => { setReason(""); toast(`Abort sent to ${name}.`); } })}>
          Abort step
        </Button>
        <Button variant="outline" disabled={busy || reason === ""} onClick={() => { setReason(""); abort.reset(); }}>Keep running</Button>
      </div>
      <WriteError error={abort.error} what="abort" className="mt-2" />
      <p className="mt-2.5 text-[13px] text-muted-fg">model <b className="font-semibold text-fg">{step.model || "default model"}</b></p>
    </Card>
  );
}
