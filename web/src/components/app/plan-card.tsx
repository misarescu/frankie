// The planner's breakdown in the approvals inbox (D178): the proposal as an
// editable tree, and the decision under it. Approving saves any edits first,
// then writes the issues to the project's git host as drafts; nothing written
// starts by itself. Sending it back needs feedback, and the planner runs again.

import { useQuery } from "@tanstack/react-query";
import { CheckIcon, ExternalLinkIcon, ListTreeIcon, SaveIcon, Undo2Icon } from "lucide-react";
import { useState } from "react";
import { useDecidePlan, useEditPlan } from "@/api/mutations";
import { meQuery } from "@/api/queries";
import { canOperate, effectiveRole, issueProject } from "@/auth";
import { AppLink } from "@/components/app/AppLink";
import { InboxCard } from "@/components/app/approvals-cards";
import { IssueLink } from "@/components/app/IssueLink";
import { PlanEditor } from "@/components/app/plan-editor";
import { SplitEditor } from "@/components/app/split-editor";
import { WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import { checkPlan, checkSplit, planCounts, samePlan, type PlanEdge, type PlanInbox, type PlanItem } from "@/plan";
import { paths } from "@/paths";
import { editedNote } from "@/spec-edit";

const link = "inline-flex items-center gap-1 text-xs text-primary hover:underline";

// PlanCard is one plan waiting in the inbox: the epic it breaks down, or the
// story it splits across repositories (D198), the planner's note, the
// proposal to edit, and the decision.
export function PlanCard({ plan }: { plan: PlanInbox }) {
  const me = useQuery(meQuery());
  const writable = canOperate(effectiveRole(me.data, issueProject(plan.key)));
  // draft is what the person changed; null shows the proposal as saved.
  const [draft, setDraft] = useState<{ items: PlanItem[]; edges: PlanEdge[] } | null>(null);
  const [feedback, setFeedback] = useState("");
  const edit = useEditPlan();
  const decide = useDecidePlan();
  const split = plan.kind === "split";
  const items = draft?.items ?? plan.items;
  const edges = draft?.edges ?? plan.edges;
  const dirty = draft !== null && !samePlan(draft.items, plan.items, draft.edges, plan.edges);
  const problem = split ? checkSplit(items, edges, plan.repositories) : checkPlan(items);
  const noun = split ? "split" : "plan";
  const things = split ? "sub-issues" : "issues";
  const writing = plan.state === "approving";
  const busy = edit.isPending || decide.isPending || decide.isSuccess || writing;
  const remaining = items.filter((i) => !plan.written.some((w) => w.id === i.id)).length;

  const save = () => edit.mutate({ key: plan.key, items, edges }, { onSuccess: () => { setDraft(null); toast(`Saved the ${noun} of ${plan.key}.`); } });
  const approve = () => {
    const write = () => decide.mutate({ key: plan.key, decision: "approve", feedback: "" }, {
      onSuccess: (r) => {
        const n = r.written?.length ?? items.length;
        toast(r.warnings?.length ? `Wrote ${n} ${things} under ${plan.key}; the host kept some without their links.` : `Wrote ${n} ${things} under ${plan.key}.`);
      },
    });
    if (!dirty) return write();
    edit.mutate({ key: plan.key, items, edges }, { onSuccess: () => { setDraft(null); write(); } });
  };
  const sendBack = () => decide.mutate({ key: plan.key, decision: "reject", feedback }, {
    onSuccess: (r) => { setFeedback(""); toast(r.restarted ? `Sent the ${noun} of ${plan.key} back; the planner is working on it.` : (r.warning ?? `Sent the ${noun} of ${plan.key} back.`)); },
  });

  return (
    <InboxCard
      label={plan.key}
      icon={<ListTreeIcon />}
      kind={split ? "Split approval" : "Plan approval"}
      meta={[<span>{planCounts(items, edges, plan.kind)}</span>, <span>in {plan.project}</span>, ...(plan.written.length > 0 ? [<span>{plan.written.length} of {plan.items.length} written</span>] : [])]}
      title={`Approve the ${noun} of ${plan.key}`}
      links={
        <>
          <IssueLink issueKey={plan.key} title={plan.title} />
          {plan.run_id && <AppLink href={paths.run(plan.run_id)} className={link}>Planning run</AppLink>}
          {plan.source_ref && <a href={plan.source_ref} target="_blank" rel="noreferrer" className={link}>Source<ExternalLinkIcon className="size-3" /></a>}
        </>
      }
      footer={
        writable ? (
          <div className="grid gap-2">
            <Textarea aria-label="Feedback for the planner" rows={2} maxLength={4000} disabled={busy || plan.written.length > 0}
              placeholder={plan.written.length > 0 ? "Some issues are already written; approve to write the rest, or remove them from the plan" : "Feedback (required to send it back: what the planner should change)"}
              value={feedback} onChange={(e) => setFeedback(e.target.value)} />
            <div className="flex flex-wrap items-center gap-2">
              <Button disabled={busy || !!problem} onClick={approve}>
                <CheckIcon className="size-3.5" />{plan.written.length > 0 ? `Write the remaining ${remaining}` : `Approve and write ${items.length} ${things}`}
              </Button>
              {dirty && (
                <Button variant="outline" disabled={busy || !!problem} onClick={save}><SaveIcon className="size-3.5" />Save changes</Button>
              )}
              <Button variant="outline" disabled={busy || feedback.trim() === "" || plan.written.length > 0} onClick={sendBack}>
                <Undo2Icon className="size-3.5" />Send back with feedback
              </Button>
              <Button asChild variant="outline"><AppLink href={paths.issue(plan.key)}>Open {plan.key}</AppLink></Button>
            </div>
            {dirty && !problem && <p className="text-xs text-muted-fg">You changed the {noun}; approving saves your changes first.</p>}
            {problem && <p role="alert" className="text-xs text-bad">{problem}</p>}
            <WriteError error={edit.error ?? decide.error} />
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-fg">
            <span>Viewer role is read-only; ask a member or admin to decide this plan.</span>
            <Button asChild variant="outline"><AppLink href={paths.issue(plan.key)}>Open {plan.key}</AppLink></Button>
          </div>
        )
      }
    >
      {plan.summary && <p className="mt-2 max-w-[75ch] text-[13px] leading-relaxed whitespace-pre-wrap text-muted-fg [overflow-wrap:anywhere]">{plan.summary}</p>}
      {plan.edited_by && <p className="mt-2 text-xs text-muted-fg">The {noun} was {editedNote(plan.edited_by)}; the note above is the planner's.</p>}
      {plan.write_error && (
        <Alert tone="warn" className="mt-3">
          <p className="[overflow-wrap:anywhere]">
            The last approval stopped after {plan.written.length} of {plan.items.length} {things}: {plan.write_error}. Approve again to continue after the ones written.
          </p>
        </Alert>
      )}
      {writing && <p role="status" className="mt-3 text-xs text-muted-fg">{plan.approved_by ?? "Someone"} is writing the issues to the git host.</p>}
      <div className="mt-3">
        {split ? (
          <SplitEditor items={items} edges={edges} written={plan.written} repositories={plan.repositories} flags={plan.flags} readOnly={!writable || busy}
            onChange={(i, e) => setDraft({ items: i, edges: e })} />
        ) : (
          <PlanEditor items={items} written={plan.written} flags={plan.flags} readOnly={!writable || busy} onChange={(i) => setDraft({ items: i, edges })} />
        )}
      </div>
    </InboxCard>
  );
}
