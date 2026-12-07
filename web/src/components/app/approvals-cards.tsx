import { ChevronDownIcon } from "lucide-react";
import type { ReactNode } from "react";
import { AdviceNote } from "@/components/app/advice-note";
import { AppLink } from "@/components/app/AppLink";
import { GateDecision, QuestionAnswer, SpecDecision, TriageChoice } from "@/components/app/decisions";
import { IssueLink } from "@/components/app/IssueLink";
import { StatusBadge } from "@/components/app/StatusBadge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { expiresIn, type Approval } from "@/approvals";
import { ago, shortSHA } from "@/format";
import { gateChecks } from "@/gate-checks";
import { flagGateKey, gateTitle, isProtected, previewGateNumber, releaseGateSHA } from "@/inbox";
import { paths } from "@/paths";
import type { Question } from "@/questions";
import type { Spec } from "@/specs";
import type { TriageInbox } from "@/triage";
import { editedNote } from "@/spec-edit";

const link = "link text-[13px]";

// InboxCard is one item of the approvals inbox (the mock's plate): a kind line
// in mono, the title, the "awaiting you" badge at the top right, what it is
// about, and the decision inline beneath. Each is a section named by its key,
// so it can be found by what it is about.
export function InboxCard({ label, kind, meta, title, links, children, footer }: {
  label: string; kind: string; meta: ReactNode[]; title: string;
  links: ReactNode; children?: ReactNode; footer: ReactNode;
}) {
  return (
    <section aria-label={label} className="plate min-w-0 bg-card px-[13px] py-3 outline -outline-offset-1 outline-line">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="mono text-xs text-muted-fg lowercase [overflow-wrap:anywhere]">
            {[kind, ...meta].map((m, n) => <span key={n}>{n > 0 && " · "}{m}</span>)}
          </div>
          <h2 className="display mt-0.5 text-[15px] leading-5 [overflow-wrap:anywhere]">{title}</h2>
        </div>
        <StatusBadge status="awaiting_human" className="shrink-0" />
      </div>
      <div className="row mt-2 flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 [overflow-wrap:anywhere]">{links}</div>
      {children}
      <div className="mt-3">{footer}</div>
    </section>
  );
}

const Reason = ({ children }: { children: ReactNode }) => (
  <p className="mt-2 max-w-[75ch] text-[13px] leading-relaxed whitespace-pre-wrap text-muted-fg [overflow-wrap:anywhere]">{children}</p>
);

// GateCard is a human gate: on an issue (protected changes, a merge approval
// with request changes, a bug-fix decision) or before a release stage (D139),
// which links to its release instead of an issue, or before a preview check
// of a change request no run opened (D158), which names that change request,
// or before a feature flag's rollout step (D161), which links to the project's
// Flags page; findingRelease while the
// runs and releases that name it are still loading.
export function GateCard({ approval: a, release, findingRelease = false }: {
  approval: Approval; release?: { id?: string; name?: string }; findingRelease?: boolean;
}) {
  const sha = releaseGateSHA(a);
  const check = previewGateNumber(a) !== undefined;
  const flag = flagGateKey(a);
  const prot = !sha && !check && !flag && isProtected(a);
  const expiry = expiresIn(a.expires_at);
  return (
    <InboxCard
      label={a.issue_key}
      kind={sha ? "release gate" : check ? "preview check" : flag ? "flag rollout step" : prot ? "protected paths" : a.can_request_changes ? "merge approval" : "human gate"}
      meta={[...(sha || check || flag ? [] : [a.issue_key]), <span title={a.created_at}>{ago(a.created_at)}</span>, <span title={a.expires_at}>{expiry === "expired" ? "expired" : `expires in ${expiry}`}</span>]}
      title={gateTitle(a, release?.name)}
      links={
        <>
          {sha
            ? release?.id
              ? <AppLink href={paths.release(release.id)} className="link">{a.issue_title}</AppLink>
              : findingRelease
                ? <span className="text-muted-fg">{a.issue_title} <span role="status" className="text-xs">finding the release</span></span>
                : <span>{a.issue_title}</span>
            : check
              ? <span className="[overflow-wrap:anywhere]">{a.issue_title}</span>
              : flag
                ? (a.flag_project
                  ? <AppLink href={paths.flags(a.flag_project)} className="link">{a.issue_title}</AppLink>
                  : <span className="[overflow-wrap:anywhere]">{a.issue_title}</span>)
                : <IssueLink issueKey={a.issue_key} title={a.issue_title} />}
          <AppLink href={paths.run(a.run_id, a.step_run_id)} className={link} title={`the ${a.step} step`}>Watch the run</AppLink>
          {a.change_request_url && (
            <a href={a.change_request_url} target="_blank" rel="noreferrer" className={link}>Review the change request</a>
          )}
          {a.commit_sha && <span className="meta text-xs text-muted-fg">at <span className="mono" title={a.commit_sha}>{shortSHA(a.commit_sha)}</span></span>}
        </>
      }
      footer={<GateDecision approval={a} />}
    >
      <Reason>{a.reason}</Reason>
      {sha && <GateChecks approval={a} />}
      <AdviceNote advice={a.advice} />
    </InboxCard>
  );
}

// GateChecks lists the checks before a release gate's stage (D139, D252,
// D281), one row each with its status badge: each earlier stage's
// verification and the Verify run, linked; a Verify run of an earlier build is
// muted and its badge says the release was not verified.
function GateChecks({ approval: a }: { approval: Approval }) {
  const rows = gateChecks(a);
  if (rows.length === 0) return null;
  return (
    <ul aria-label="Checks before this stage" className="mt-2 grid gap-1.5 text-[13px]">
      {rows.map((r) => (
        <li key={r.key} className="flex items-start gap-2">
          <Badge tone={r.tone} className="w-[7.5rem] shrink-0">{r.status}</Badge>
          <span className={r.muted ? "min-w-0 text-muted-fg" : "min-w-0"}>
            {r.runId
              ? <AppLink href={paths.verifyRun(r.runId)} className={r.muted ? "link text-muted-fg" : "link"}>{r.title}</AppLink>
              : <span className="font-medium">{r.title}</span>}
            <span className="text-muted-fg"> {r.detail}</span>
          </span>
        </li>
      ))}
    </ul>
  );
}

// QuestionCard is an agent's question (D55); the agent waits for the answer.
export function QuestionCard({ question: q }: { question: Question }) {
  return (
    <InboxCard
      label={q.issue_key}
      kind="question"
      meta={[q.issue_key, `the ${q.step} step`, <span title={q.created_at}>{ago(q.created_at)}</span>]}
      title={q.question}
      links={
        <>
          <IssueLink issueKey={q.issue_key} title={q.issue_title} />
          <AppLink href={paths.run(q.run_id, q.step_run_id)} className={link}>Watch the run</AppLink>
        </>
      }
      footer={<QuestionAnswer question={q} />}
    >
      <p className="mt-1 max-w-[75ch] text-[13px] leading-relaxed text-muted-fg">The agent is paused until you answer. Your answer goes to the agent and to later steps of the issue.</p>
    </InboxCard>
  );
}

// SpecCard is a refined spec waiting for approval before its issue runs
// (D64): the refiner's summary, the spec it wrote with its acceptance
// criteria and the files it expects to touch, and the original text.
export function SpecCard({ spec: s }: { spec: Spec }) {
  return (
    <InboxCard
      label={s.key}
      kind="spec"
      meta={[s.key, `${s.type} in ${s.project}`, ...(s.requested_by ? [`requested by ${s.requested_by}`] : [])]}
      title={s.title}
      links={
        <>
          <IssueLink issueKey={s.key} title={s.title} />
          {s.run_id && <AppLink href={paths.run(s.run_id)} className={link}>Refinement run</AppLink>}
          {s.source_ref && <a href={s.source_ref} target="_blank" rel="noreferrer" className={link}>Source issue</a>}
        </>
      }
      footer={
        <SpecDecision issueKey={s.key}>
          <Button asChild variant="outline"><AppLink href={paths.issue(s.key)}>Open {s.key}</AppLink></Button>
        </SpecDecision>
      }
    >
      {s.summary && <Reason>{s.summary}</Reason>}
      {s.edited_by && <p className="mt-2 text-xs text-muted-fg">The refined spec was {editedNote(s.edited_by)}; the note above is the refiner's.</p>}
      <div className="mt-3 space-y-3 text-[13px]">
        <div>
          <h4 className="field-label">Refined spec</h4>
          <div className="scroll-thin mt-1 max-h-72 overflow-y-auto bg-code px-3 py-2 leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]">
            {s.spec || <span className="text-muted-fg">(no description)</span>}
          </div>
        </div>
        {s.acceptance_criteria.length > 0 && (
          <div>
            <h4 className="field-label">Acceptance criteria</h4>
            <ul className="mt-1 list-disc space-y-0.5 pl-5 [overflow-wrap:anywhere]">{s.acceptance_criteria.map((c, i) => <li key={i}>{c}</li>)}</ul>
          </div>
        )}
        {s.file_hints.length > 0 && (
          <p className="flex flex-wrap items-center gap-1.5 text-xs text-muted-fg">
            touches {s.file_hints.map((f) => <span key={f} className="mono bg-muted px-1.5 py-0.5 text-fg [overflow-wrap:anywhere]">{f}</span>)}
          </p>
        )}
        <Collapsible>
          <CollapsibleTrigger className="group inline-flex cursor-pointer items-center gap-1 text-xs font-medium text-muted-fg hover:text-fg">
            <ChevronDownIcon className="size-3.5 transition-transform group-data-[state=closed]:-rotate-90" />
            Original text
          </CollapsibleTrigger>
          <CollapsibleContent className="scroll-thin mt-1 max-h-72 overflow-y-auto border border-line px-3 py-2 whitespace-pre-wrap text-muted-fg [overflow-wrap:anywhere]">
            {s.original_spec || "(no description)"}
          </CollapsibleContent>
        </Collapsible>
      </div>
    </InboxCard>
  );
}

// TriageCard is the workflow triage picked for an issue, waiting for a person
// to confirm it or choose another (`triage: confirm`, D220, D270): the pick
// with its reason, and every candidate with what it is for.
export function TriageCard({ triage: t }: { triage: TriageInbox }) {
  const d = t.triage;
  return (
    <InboxCard
      label={t.key}
      kind="triage"
      meta={[t.key, `${t.type} in ${t.project}`, ...(t.requested_by ? [`requested by ${t.requested_by}`] : [])]}
      title={t.title}
      links={
        <>
          <IssueLink issueKey={t.key} title={t.title} />
          {d.run_id && <AppLink href={paths.run(d.run_id)} className={link}>Triage run</AppLink>}
          {t.source_ref && <a href={t.source_ref} target="_blank" rel="noreferrer" className={link}>Source issue</a>}
        </>
      }
      footer={
        <TriageChoice issueKey={t.key} triage={d}>
          <Button asChild variant="outline"><AppLink href={paths.issue(t.key)}>Open {t.key}</AppLink></Button>
        </TriageChoice>
      }
    >
      <p className="mt-1 text-[13px]"><span className="text-muted-fg">Triage picked </span><span className="mono font-medium">{d.picked}</span></p>
      {d.reason && <Reason>{d.reason}</Reason>}
      <ul className="mt-3 space-y-1 text-[13px]">
        {d.candidates.map((c) => (
          <li key={c.name} className="[overflow-wrap:anywhere]"><span className="mono font-medium">{c.name}</span>{c.description && <span className="text-muted-fg">: {c.description}</span>}</li>
        ))}
      </ul>
    </InboxCard>
  );
}
