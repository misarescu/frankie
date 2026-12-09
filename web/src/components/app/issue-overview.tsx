import { Fragment, useEffect, useId, useState, type ReactNode } from "react";
import { AppLink } from "@/components/app/AppLink";
import { SpecDecision } from "@/components/app/decisions";
import { IssueChildrenShort } from "@/components/app/issue-children";
import { LiveRunCard } from "@/components/app/issue-live-run";
import { SpecEditable } from "@/components/app/spec-editor";
import { IssueLink } from "@/components/app/IssueLink";
import { StatusBadge } from "@/components/app/StatusBadge";
import { ProofCard } from "@/components/app/verify-proof";
import { Badge } from "@/components/ui/badge";
import { Card } from "@/components/ui/card";
import { issueProject } from "@/auth";
import { formatWhen } from "@/format";
import { specDecidable, type IssueDetail, type IssueRef } from "@/issues";
import { latestRun, watch, type LiveRunRef } from "@/live";
import { paths } from "@/paths";
import { triageSummary } from "@/triage";
import { entryHref, previewForChangeRequest, removeReason, statusLabel, statusTone, type Preview } from "@/previews";

// useWatched is the runs the Overview follows (M5.1): an issue that does the
// work its latest run, finished or not; a parent the runs in progress under
// it. A run that finishes while the page is open stays with its outcome.
function useWatched(issue: IssueDetail): LiveRunRef[] {
  const latest = latestRun(issue);
  const incoming = issue.children.length > 0 ? issue.live_runs : [...issue.live_runs, ...(latest ? [latest] : [])];
  const [watched, setWatched] = useState(() => watch([], incoming));
  const sig = JSON.stringify(incoming);
  useEffect(() => setWatched((w) => watch(w, JSON.parse(sig) as LiveRunRef[])), [sig]);
  return watched;
}

// PreviewLink is a change request's preview environment (M20.1, D264): the
// address people open once it is ready, else where it stands, and the previews
// page for the rest.
function PreviewLink({ preview: p, project }: { preview?: Preview; project: string }) {
  if (!p) return null;
  const href = p.status === "ready" ? entryHref(p) : undefined;
  return (
    <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px]" data-testid="preview-link">
      {href
        ? <a href={href} target="_blank" rel="noreferrer" className="link inline-block min-h-6 py-0.5">Open preview</a>
        : <Badge tone={statusTone[p.status]} title={p.status === "removed" ? removeReason(p.remove_reason) : p.error}>preview {statusLabel[p.status]}</Badge>}
      {project && <AppLink href={paths.previews(project)} className="link inline-block min-h-6 py-0.5">all previews</AppLink>}
    </span>
  );
}

// Plate is one of the Overview's panels (the mock's .plate with an h2).
function Plate({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  return (
    <Card className="px-[13px] py-3" aria-labelledby={id}>
      <h2 id={id} className="display text-[15px] leading-5">{title}</h2>
      {children}
    </Card>
  );
}

// Dl is the mock's two-column definition list; one column at phone width.
function Dl({ children }: { children: ReactNode }) {
  return (
    <dl className="mt-2 grid grid-cols-[minmax(110px,auto)_minmax(0,1fr)] gap-x-3.5 gap-y-1.5 text-[13.5px] max-sm:grid-cols-1 max-sm:gap-y-0 [&_dd]:min-w-0 [&_dd]:[overflow-wrap:anywhere] max-sm:[&_dd]:mb-1.5 [&_dt]:text-muted-fg">
      {children}
    </dl>
  );
}

const none = <span className="text-muted-fg">none</span>;

function Refs({ refs }: { refs: IssueRef[] }) {
  if (refs.length === 0) return none;
  return (
    <ul className="space-y-1">
      {refs.map((r) => (
        <li key={r.key} className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
          <IssueLink issueKey={r.key} title={r.title} className="[overflow-wrap:anywhere]" />
          <StatusBadge status={r.status} />
          {r.mode && <span className="mono bg-muted px-1.5 py-0.5 text-[11px] font-semibold uppercase">{r.mode === "together" ? "merges together" : "after its release"}</span>}
        </li>
      ))}
    </ul>
  );
}

// PathList is files as the mock's mono list.
function PathList({ label, paths }: { label: string; paths: string[] }) {
  return (
    <>
      <div className="field-label mt-2.5 mb-1">{label}</div>
      <ul className="mono list-disc pl-[18px] text-xs font-medium [overflow-wrap:anywhere]">
        {paths.map((p) => <li key={p} className="my-[3px]">{p}</li>)}
      </ul>
    </>
  );
}

// IssueOverview is the Overview tab as the mock lays it out: the spec with its
// acceptance criteria and file hints, relations (with the overlaps) and change
// requests with their changed paths on the left; the live run and the details
// on the right. A parent's issues follow its spec.
export function IssueOverview({ issue }: { issue: IssueDetail }) {
  const watched = useWatched(issue);
  const parent = issue.children.length > 0;
  const draft = specDecidable(issue) && issue.status === "draft";
  const crs = [...issue.change_requests].reverse();
  return (
    <div className="grid items-start gap-3.5 lg:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
      <div className="grid min-w-0 content-start gap-3.5">
        <Card className="px-[13px] py-3" aria-labelledby="issue-spec">
          <SpecEditable issue={issue} text={issue.spec} modes={["source", "copy"]} heading={<h2 id="issue-spec" className="display text-[15px] leading-5">Spec</h2>}>
            {issue.spec_feedback && (
              <p className="mt-2 bg-warn-soft px-3 py-2 text-[13px] [overflow-wrap:anywhere]">
                <span className="font-medium">{issue.spec_rejected_at ? "Held" : "Last sent back"}:</span> {issue.spec_feedback}
              </p>
            )}
            {issue.spec
              ? <div className="mt-2 max-w-[72ch] text-[13.5px] leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]">{issue.spec}</div>
              : <p className="mt-2 text-[13px] text-muted-fg">No description.</p>}
          </SpecEditable>
          {issue.acceptance_criteria.length > 0 && (
            <>
              <div className="field-label mt-2.5 mb-1" title="the tests are derived from these">Acceptance criteria</div>
              <ul className="list-disc pl-[18px] text-[13.5px] [overflow-wrap:anywhere]">
                {issue.acceptance_criteria.map((c, n) => <li key={n} className="my-[3px]">{c}</li>)}
              </ul>
            </>
          )}
          {issue.file_hints.length > 0 && <PathList label="File hints" paths={issue.file_hints} />}
          {draft && (
            <div className="mt-3 space-y-2 border-t border-line pt-3">
              <p className="text-xs text-muted-fg">
                {issue.spec_rejected_at ? "Held: approve the spec as written, or ask again (Refine again) to have it refined." : "Approve the spec as written, or send it back with what to change."}
              </p>
              <SpecDecision key={issue.spec_rejected_at ?? "draft"} issueKey={issue.key} />
            </div>
          )}
        </Card>
        {issue.proof && (
          <Plate title="Proof">
            <div className="mt-2"><ProofCard proof={issue.proof} /></div>
          </Plate>
        )}
        {parent && <IssueChildrenShort issue={issue} />}
        <Plate title="Relations">
          <Dl>
            {issue.parent && <><dt>Part of</dt><dd><Refs refs={[issue.parent]} /></dd></>}
            <dt>Waits for</dt><dd><Refs refs={issue.depends_on} /></dd>
            <dt>Needed by</dt><dd><Refs refs={issue.dependents} /></dd>
            {issue.overlaps.length > 0 && (
              <>
                <dt>Overlaps with in-flight work</dt>
                <dd className="space-y-1">
                  {issue.overlaps.map((o) => (
                    <p key={o.key + o.with}>
                      <IssueLink issueKey={o.with} /> also touches
                      <span className="mono mt-1 block text-xs font-medium">{o.paths.join(", ")}</span>
                    </p>
                  ))}
                </dd>
              </>
            )}
          </Dl>
        </Plate>
        {(crs.length > 0 || issue.changed_paths.length > 0) && (
          <Plate title="Change requests">
            {crs.length > 0 && (
              <Dl>
                {crs.map((c) => (
                  <Fragment key={c.url}>
                    <dt><a href={c.url} target="_blank" rel="noreferrer" className="link inline-block min-h-6 py-0.5">{c.repo}#{c.number}</a></dt>
                    <dd className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
                      <StatusBadge status={c.status} />
                      <PreviewLink preview={previewForChangeRequest(issue.previews ?? [], c.repo, c.number)} project={issueProject(issue.key) ?? ""} />
                    </dd>
                  </Fragment>
                ))}
              </Dl>
            )}
            {issue.changed_paths.length > 0 && <PathList label="Changed paths" paths={issue.changed_paths} />}
          </Plate>
        )}
      </div>
      <div className="grid min-w-0 content-start gap-3.5">
        {watched.map((r) => <LiveRunCard key={r.id} run={r} showIssue={r.issue_key !== issue.key} />)}
        <Plate title="Details">
          <Dl>
            <dt>Project</dt><dd>{issue.project}</dd>
            <dt>Priority</dt><dd>P{issue.priority}</dd>
            {issue.labels.length > 0 && (
              <>
                <dt>Labels</dt>
                <dd className="mono text-xs font-medium">{issue.labels.join(", ")}</dd>
              </>
            )}
            {issue.triage && triageSummary(issue.triage) && (
              <>
                <dt>Workflow</dt>
                <dd className="[overflow-wrap:anywhere]">
                  {triageSummary(issue.triage)}
                  {issue.triage.run_id && <> <AppLink href={paths.run(issue.triage.run_id)} className="link">triage run</AppLink></>}
                </dd>
              </>
            )}
            <dt>Created</dt><dd>{formatWhen(issue.created_at)}{issue.created_by && <span className="text-muted-fg"> by {issue.created_by}</span>}</dd>
            {issue.proposed_by && (
              <>
                <dt>Proposed by</dt>
                <dd>
                  an agent, in <AppLink href={paths.run(issue.proposed_by.run_id, issue.proposed_by.step_run_id)} className="link">the {issue.proposed_by.step_id} step</AppLink> of
                  its run{issue.proposed_by.issue_key && <> on <IssueLink issueKey={issue.proposed_by.issue_key} /></>}
                  <span className="text-muted-fg">; it waits for a person to start it</span>
                </dd>
              </>
            )}
            <dt>Start request</dt>
            <dd>
              {issue.start_requested_by
                ? <>{issue.start_requested_by}{issue.start_requested_via && <> through <IssueLink issueKey={issue.start_requested_via} /></>}
                  {issue.start_requested_at && <span className="text-muted-fg">, {formatWhen(issue.start_requested_at)}</span>}</>
                : none}
            </dd>
            {(issue.spec_approved_by || issue.spec_rejected_at) && (
              <>
                <dt>Spec</dt>
                <dd>
                  {issue.spec_approved_by
                    ? <>approved by {issue.spec_approved_by}{issue.spec_approved_at && <span className="text-muted-fg">, {formatWhen(issue.spec_approved_at)}</span>}</>
                    : <>held since {formatWhen(issue.spec_rejected_at!)}</>}
                </dd>
              </>
            )}
            {issue.closed_at && (
              <>
                <dt>Closed</dt>
                <dd>{formatWhen(issue.closed_at)}{issue.closed_by && <span className="text-muted-fg"> by {issue.closed_by}</span>}</dd>
              </>
            )}
            <dt>Tokens</dt>
            <dd className="tnum">{(issue.usage.input_tokens + issue.usage.output_tokens).toLocaleString("en-US")}</dd>
          </Dl>
        </Plate>
      </div>
    </div>
  );
}
