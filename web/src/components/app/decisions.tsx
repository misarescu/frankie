// The decisions a person makes, used by the approvals inbox and by the
// banner on an issue page: a human gate (docs/spec/03, D92), an agent's
// question (D55) and a refined spec (D64). Each sends its write, shows the
// API's error next to its buttons, and leaves the item to disappear when the
// queries refresh.

import { useQuery } from "@tanstack/react-query";
import { useId, useState, type ReactNode } from "react";
import { useAnswerQuestion, useDecideGate, useDecideSpec, useDecideTriage } from "@/api/mutations";
import { meQuery } from "@/api/queries";
import { can, issueProject } from "@/auth";
import { WriteError } from "@/components/app/states";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import { approvalHelp, type Approval, type Decision } from "@/approvals";
import { canDecideGate } from "@/inbox";
import type { Question } from "@/questions";
import type { TriageDecision } from "@/triage";

const decided: Record<Decision, string> = { approve: "Approved", reject: "Rejected", "request-changes": "Changes requested" };

// GateDecision approves or rejects a human gate, or requests changes where
// the gate takes it; a comment goes with the decision, and requesting
// changes needs one (the coder gets it).
export function GateDecision({ approval, children }: { approval: Pick<Approval, "step_run_id" | "can_request_changes" | "step" | "issue_key" | "project">; children?: ReactNode }) {
  const me = useQuery(meQuery());
  const writable = canDecideGate(me.data, approval);
  const help = approvalHelp(approval);
  const id = useId();
  const [comment, setComment] = useState("");
  const m = useDecideGate();
  const send = (decision: Decision) =>
    m.mutate({ gateID: approval.step_run_id, decision, comment }, {
      onSuccess: () => toast(`${decided[decision]}: ${approval.issue_key ? `${approval.issue_key} · ` : ""}${approval.step}.`),
    });
  if (!writable) {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-fg">
        <span>Your role here does not include deciding this gate; ask someone who can.</span>
        {children}
      </div>
    );
  }
  const busy = m.isPending || m.isSuccess;
  return (
    <div className="grid gap-2">
      <label htmlFor={`${id}-c`} className="field-label">Comment</label>
      <Textarea id={`${id}-c`} rows={2} maxLength={4000} placeholder={help.placeholder} value={comment} disabled={busy} onChange={(e) => setComment(e.target.value)} />
      <div className="flex flex-wrap items-center gap-2">
        <Button disabled={busy} onClick={() => send("approve")}>Approve</Button>
        {approval.can_request_changes && (
          <Button variant="outline" disabled={busy || comment.trim() === ""} onClick={() => send("request-changes")}>Request changes</Button>
        )}
        <Button variant="destructive" disabled={busy} onClick={() => send("reject")}>{help.reject}</Button>
        {children}
        {m.isSuccess && <span className="text-xs text-muted-fg">Sent; the run continues.</span>}
      </div>
      <WriteError error={m.error} />
    </div>
  );
}

// QuestionAnswer answers an agent's question; the agent gets the answer as
// its tool's result, and later steps of the issue see it (D56).
export function QuestionAnswer({ question, children }: { question: Pick<Question, "id" | "project" | "issue_key">; children?: ReactNode }) {
  const me = useQuery(meQuery());
  const writable = can(me.data, question.project, "agents.interact");
  const id = useId();
  const [text, setText] = useState("");
  const m = useAnswerQuestion();
  if (!writable) {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-fg">
        <span>Your role here does not include answering agents; ask someone who can.</span>
        {children}
      </div>
    );
  }
  const busy = m.isPending || m.isSuccess;
  return (
    <div className="grid gap-2">
      <label htmlFor={`${id}-a`} className="field-label">Your answer</label>
      <Textarea id={`${id}-a`} rows={2} maxLength={8000} placeholder="Answer the agent"
        value={text} disabled={busy} onChange={(e) => setText(e.target.value)} />
      <div className="flex flex-wrap items-center gap-2">
        <Button disabled={busy || text.trim() === ""}
          onClick={() => m.mutate({ questionID: question.id, text }, { onSuccess: () => toast(`Answered the question on ${question.issue_key}.`) })}>
          Answer
        </Button>
        {children}
        {m.isSuccess && <span className="text-xs text-muted-fg">Sent; the agent continues.</span>}
      </div>
      <WriteError error={m.error} />
    </div>
  );
}

// SpecDecision approves a refined spec (it becomes the issue's, and the issue
// starts once its dependencies are done) or sends it back to the refiner,
// which needs feedback saying what to change.
export function SpecDecision({ issueKey, children }: { issueKey: string; children?: ReactNode }) {
  const me = useQuery(meQuery());
  const writable = can(me.data, issueProject(issueKey), "specs.edit");
  const id = useId();
  const [comment, setComment] = useState("");
  const m = useDecideSpec();
  if (!writable) {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-fg">
        <span>Your role here does not include deciding specs; ask someone who can.</span>
        {children}
      </div>
    );
  }
  const busy = m.isPending || m.isSuccess;
  return (
    <div className="grid gap-2">
      <label htmlFor={`${id}-f`} className="field-label">Feedback for the refiner</label>
      <Textarea id={`${id}-f`} rows={2} maxLength={4000} placeholder="Required to send it back: what the refiner should change"
        value={comment} disabled={busy} onChange={(e) => setComment(e.target.value)} />
      <div className="flex flex-wrap items-center gap-2">
        <Button disabled={busy} onClick={() => m.mutate({ key: issueKey, decision: "approve", comment }, { onSuccess: () => toast(`Approved the spec of ${issueKey}.`) })}>
          Approve spec
        </Button>
        <Button variant="outline" disabled={busy || comment.trim() === ""}
          onClick={() => m.mutate({ key: issueKey, decision: "reject", comment }, { onSuccess: () => toast(`Sent the spec of ${issueKey} back to the refiner.`) })}>
          Send back with feedback
        </Button>
        {children}
      </div>
      <WriteError error={m.error} />
    </div>
  );
}

// TriageDecision confirms the workflow triage picked, or chooses another of
// the candidates (D270). The issue runs the chosen workflow.
export function TriageChoice({ issueKey, triage, children }: { issueKey: string; triage: TriageDecision; children?: ReactNode }) {
  const me = useQuery(meQuery());
  const writable = can(me.data, issueProject(issueKey), "issues.write");
  const id = useId();
  const initial = triage.picked || triage.candidates[0]?.name || "";
  const [choice, setChoice] = useState(initial);
  const m = useDecideTriage();
  if (!writable) {
    return (
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-fg">
        <span>Your role here does not include choosing a workflow; ask someone who can.</span>
        {children}
      </div>
    );
  }
  const busy = m.isPending || m.isSuccess;
  const changed = choice !== triage.picked;
  return (
    <div className="grid gap-2">
      <label htmlFor={`${id}-w`} className="field-label">Workflow to run</label>
      <div className="flex flex-wrap items-center gap-2">
        <Select id={`${id}-w`} className="w-auto min-w-48" value={choice} disabled={busy} onChange={(e) => setChoice(e.target.value)}>
          {triage.candidates.map((c) => <option key={c.name} value={c.name}>{c.name}{c.name === triage.picked ? " (picked)" : ""}</option>)}
        </Select>
        <Button disabled={busy || choice === ""}
          onClick={() => m.mutate({ key: issueKey, workflow: choice }, { onSuccess: () => toast(`${issueKey} runs ${choice}.`) })}>
          {changed ? "Use this workflow" : "Confirm"}
        </Button>
        {children}
      </div>
      <WriteError error={m.error} />
    </div>
  );
}
