import { useQuery } from "@tanstack/react-query";
import { ExternalLinkIcon, FileTextIcon, ListTreeIcon, MessageCircleQuestionIcon, RouteIcon, ShieldAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { approvalsQuery, questionsQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { GateDecision, QuestionAnswer, SpecDecision, TriageChoice } from "@/components/app/decisions";
import { InboxAlert } from "@/components/app/states";
import { SpecEditable } from "@/components/app/spec-editor";
import { Button } from "@/components/ui/button";
import { formatWhen, shortSHA } from "@/format";
import { planCounts, planWaits } from "@/plan";
import type { IssueDetail } from "@/issues";
import { editedNote } from "@/spec-edit";
import { paths, type ApprovalKind } from "@/paths";
import { triageWaits } from "@/triage";

function Banner({ icon, title, children }: { icon: ReactNode; title: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="space-y-3 rounded-lg border border-warn/40 bg-warn-soft px-4 py-3">
      <div className="flex min-w-0 items-start gap-3">
        <span className="mt-0.5 shrink-0 text-warn">{icon}</span>
        <div className="min-w-0 flex-1 space-y-1">
          <h2 className="display text-[14px] [overflow-wrap:anywhere]">{title}</h2>
          {children}
        </div>
      </div>
    </section>
  );
}

const openInbox = (kind: ApprovalKind) => (
  <Button asChild variant="outline"><AppLink href={paths.approvals(kind)}>Open in Approvals</AppLink></Button>
);

// IssueWaiting shows what waits for a person on this issue, decided in
// place: a human gate of its run (D43, D92), an agent's question (D55) and a
// refined spec (D64). The approvals inbox lists the same across projects.
export function IssueWaiting({ issue }: { issue: IssueDetail }) {
  const approvalsRead = useQuery(approvalsQuery());
  const questionsRead = useQuery(questionsQuery());
  const gates = (approvalsRead.data ?? []).filter((a) => a.issue_key === issue.key);
  const questions = (questionsRead.data ?? []).filter((q) => q.issue_key === issue.key);
  const proposal = issue.status === "refining" ? issue.spec_proposal : undefined;
  const alert = <InboxAlert reads={[approvalsRead, questionsRead]} />;
  // The planner's breakdown of an issue (D178), or its split across
  // repositories (D198): while it runs, while it waits in the inbox, and after
  // it was sent back. The proposal's kind says which, not the issue's type (D214);
  // before the first proposal there is none, and the banner says only that the planner works.
  const plan = issue.plan;
  const split = plan?.kind === "split";
  const noun = split ? "split" : "plan";
  const planning = issue.planning === true;
  const planRun = issue.runs.find((r) => r.workflow.startsWith("plan@"));
  const planBanner = planning || planWaits(plan) || plan?.state === "rejected";
  // Triage's pick of the workflow (D270): while it works and, with
  // `triage: confirm`, while it waits for a person to confirm or change it.
  const triage = issue.triage;
  const triageRunning = triage?.state === "running";
  const triageBanner = triageRunning || triageWaits(triage);
  if (gates.length === 0 && questions.length === 0 && !proposal && !planBanner && !triageBanner) return alert;
  return (
    <div className="space-y-3">
      {alert}
      {gates.map((a) => (
        <Banner key={a.step_run_id} icon={<ShieldAlertIcon className="size-4" />} title={`Gate ${a.step} waits for your decision`}>
          <p className="text-[13px] text-muted-fg [overflow-wrap:anywhere]">{a.reason}</p>
          <p className="flex flex-wrap gap-x-3 text-xs text-muted-fg">
            {a.commit_sha && <span>at <span className="mono">{shortSHA(a.commit_sha)}</span></span>}
            <AppLink href={paths.run(a.run_id, a.step_run_id)} className="link">its run</AppLink>
            {a.change_request_url && (
              <a href={a.change_request_url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 link">
                change request<ExternalLinkIcon className="size-3" aria-hidden="true" />
              </a>
            )}
          </p>
          <div className="pt-1"><GateDecision approval={a}>{openInbox("gate")}</GateDecision></div>
        </Banner>
      ))}
      {questions.map((q) => (
        <Banner key={q.id} icon={<MessageCircleQuestionIcon className="size-4" />} title={`The agent of ${q.step} asks`}>
          <p className="text-[13.5px] whitespace-pre-wrap [overflow-wrap:anywhere]">{q.question}</p>
          <p className="text-xs text-muted-fg">
            asked {formatWhen(q.created_at)} · <AppLink href={paths.run(q.run_id, q.step_run_id)} className="link">its run</AppLink>
          </p>
          <div className="pt-1"><QuestionAnswer question={q}>{openInbox("question")}</QuestionAnswer></div>
        </Banner>
      ))}
      {triage && triageRunning && (
        <Banner icon={<RouteIcon className="size-4" />} title="Triage is picking this issue's workflow">
          <p className="text-[13px] text-muted-fg">The issue runs once triage has picked one of the project's workflows.
            {triage.run_id && <> <AppLink href={paths.run(triage.run_id)} className="link">Watch the run</AppLink>.</>}
          </p>
        </Banner>
      )}
      {triage && triageWaits(triage) && (
        <Banner icon={<RouteIcon className="size-4" />} title="A workflow pick waits for confirmation">
          <p className="text-[13px] text-muted-fg [overflow-wrap:anywhere]">
            <span className="font-medium text-fg">Triage picked {triage.picked}: </span>{triage.reason}
          </p>
          <div className="pt-1"><TriageChoice issueKey={issue.key} triage={triage}>{openInbox("triage")}</TriageChoice></div>
        </Banner>
      )}
      {planning && (
        <Banner icon={<ListTreeIcon className="size-4" />} title={!plan ? "The planner is working on this issue" : split ? "The planner is splitting this issue across repositories" : "The planner is breaking this issue down"}>
          <p className="text-[13px] text-muted-fg">
            Its proposal waits in Approvals for you to edit and approve. Nothing is written until you do.
            {planRun && <> <AppLink href={paths.run(planRun.id)} className="link">Watch the run</AppLink>.</>}
          </p>
        </Banner>
      )}
      {!planning && plan && planWaits(plan) && (
        <Banner icon={<ListTreeIcon className="size-4" />} title={plan.state === "approving" ? `A ${noun} is being written` : `A ${noun} waits for approval`}>
          <p className="text-[13px] text-muted-fg [overflow-wrap:anywhere]">
            {planCounts(plan.items, plan.edges, plan.kind)}.{plan.summary && <> {plan.summary}</>}
            {plan.edited_by && <span className="ml-1.5 rounded bg-muted px-1.5 py-0.5 text-xs text-fg">edited by {plan.edited_by}</span>}
          </p>
          {plan.write_error && <p className="text-xs text-bad [overflow-wrap:anywhere]">The last approval stopped: {plan.write_error}</p>}
          <div className="pt-1">{openInbox("plan")}</div>
        </Banner>
      )}
      {!planning && plan?.state === "rejected" && (
        <Banner icon={<ListTreeIcon className="size-4" />} title={`The ${noun} was sent back`}>
          <p className="text-[13px] text-muted-fg [overflow-wrap:anywhere]">{plan.feedback}</p>
          <p className="text-xs text-muted-fg">The planner did not start again; press {split ? "Split across repositories" : "Plan again"} to run it with this feedback.</p>
        </Banner>
      )}
      {proposal && (
        <Banner icon={<FileTextIcon className="size-4" />} title="A refined spec waits for approval">
          {proposal.summary && (
            <p className="text-[13px] text-muted-fg [overflow-wrap:anywhere]">
              <span className="font-medium text-fg">The refiner: </span>{proposal.summary}
              {proposal.edited_by && <span className="ml-1.5 rounded bg-muted px-1.5 py-0.5 text-xs text-fg">{editedNote(proposal.edited_by)}</span>}
            </p>
          )}
          {!proposal.summary && proposal.edited_by && <p className="text-xs text-muted-fg">The refined spec was {editedNote(proposal.edited_by)}.</p>}
          <div className="max-h-96 overflow-y-auto rounded-md border border-line bg-card px-3 py-2">
            <SpecEditable issue={issue} text={proposal.spec} modes={["proposal"]}>
              <p className="max-w-[72ch] text-[13.5px] leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]">{proposal.spec}</p>
            </SpecEditable>
            {proposal.acceptance_criteria.length > 0 && (
              <>
                <h3 className="mt-3 text-xs font-medium text-muted-fg">Acceptance criteria</h3>
                <ol className="mt-1 list-decimal space-y-0.5 pl-5 text-[13px]">
                  {proposal.acceptance_criteria.map((c, n) => <li key={n} className="[overflow-wrap:anywhere]">{c}</li>)}
                </ol>
              </>
            )}
            {(proposal.file_hints?.length ?? 0) > 0 && (
              <p className="mt-2 text-xs text-muted-fg">touches <span className="mono [overflow-wrap:anywhere]">{proposal.file_hints!.join(", ")}</span></p>
            )}
          </div>
          <div className="pt-1"><SpecDecision issueKey={issue.key}>{openInbox("spec")}</SpecDecision></div>
        </Banner>
      )}
    </div>
  );
}
