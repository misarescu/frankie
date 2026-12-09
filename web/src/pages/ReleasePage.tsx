import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { ExternalLinkIcon, PackageXIcon, TriangleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { ApiError, approvalsQuery, issuesQuery, projectsQuery, releaseQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { GateDecision } from "@/components/app/decisions";
import { IssueLink } from "@/components/app/IssueLink";
import { PageHeader } from "@/components/app/PageHeader";
import { useCurrentProject } from "@/components/app/project";
import { Pipeline } from "@/components/app/releases-pipeline";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { StatusBadge } from "@/components/app/StatusBadge";
import { ProofCard } from "@/components/app/verify-proof";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Rail } from "@/components/ui/progress";
import type { Approval } from "@/approvals";
import { expiresIn } from "@/approvals";
import { projectCrumb, type Crumb } from "@/crumbs";
import type { Project } from "@/issues";
import { paths } from "@/paths";
import { clockTime, shortDayTime } from "@/dates";
import { formatWhen, shortID, shortSHA } from "@/format";
import { rail, statusLabel } from "@/status";
import {
  flagStateText, isLive, notDeployedText, notesLines, notesSourceText, pipelineStages, releaseTitle, repoCommits, repoShortName, unchangedRepos, verificationState, verificationsOf,
  verificationText, versionText, type Deployment, type ReleaseDetail,
} from "@/releases";
import { proofSummary } from "@/verify";
import { usd } from "@/steps";

const route = getRouteApi("/releases/$id");

// The kicker above the title reads "release · <project>" and links to the list.
const releasesCrumbs = (p: Project | undefined, last: string): Crumb[] =>
  [...(p ? [projectCrumb(p), { label: `release · ${p.name}`, href: paths.releases(p.key_prefix) }] : []), { label: last }];

// ReleasePage is one release (D130): its version and notes (D129), each
// stage's deployment with its verification and the failed tests, the gate
// before production decided in place while it waits (D139), its issues, the
// bug issue a failed verification opened and the release agent's runs.
export function ReleasePage() {
  const { id } = route.useParams();
  const rel = useQuery(releaseQuery(id));
  const projects = useQuery(projectsQuery()).data ?? [];
  const current = useCurrentProject().project;
  const project = rel.data ? projects.find((p) => p.name === rel.data.project) : current;
  useCrumbs(releasesCrumbs(project, rel.data ? releaseTitle(rel.data) : "Release"));

  if (rel.isPending) return <LoadingState rows={5} />;
  if (rel.isError && !rel.data) {
    if (rel.error instanceof ApiError && rel.error.status === 404) {
      return (
        <EmptyState level={1} icon={<PackageXIcon className="size-6" />} title="No such release"
          action={project && <Button asChild variant="outline" size="sm"><AppLink href={paths.releases(project.key_prefix)}>Open the releases of {project.name}</AppLink></Button>}>
          No release has the id <span className="mono [overflow-wrap:anywhere]">{id}</span>.
        </EmptyState>
      );
    }
    return <ErrorState level={1} error={rel.error} what="the release" onRetry={() => void rel.refetch()} />;
  }
  return <Release rel={rel.data} project={project} stale={rel.isError ? rel.error.message : undefined} />;
}

function Release({ rel, project, stale }: { rel: ReleaseDetail; project: Project | undefined; stale?: string }) {
  const runIDs = new Set(rel.runs.map((r) => r.id));
  const approvals = useQuery(approvalsQuery());
  const gates = (approvals.data ?? []).filter((a) => runIDs.has(a.run_id));
  const issues = useQuery({ ...issuesQuery(project?.name ?? ""), enabled: !!project && !!rel.bug_issue_ref }).data ?? [];
  const bugIssue = rel.bug_issue_ref ? issues.find((i) => i.source_ref === rel.bug_issue_ref) : undefined;
  const stages = pipelineStages(rel.stages, gates.map((g) => g.step));
  const several = repoCommits(rel).length > 1;
  const versions = rel.versions ?? [];
  const unchanged = unchangedRepos(rel);
  const progress = rail(stages.map((s) => s.status));
  const details = Object.fromEntries(stages.map((s) => [s.stage, stageWords(s.status, rel.deployments.find((d) => d.stage === s.stage))]));

  return (
    <div className="space-y-3.5">
      <PageHeader
        title={releaseTitle(rel)}
        sub={
          <span className="[overflow-wrap:anywhere]">
            {rel.repo} at <span className="mono" title={rel.sha}>{shortSHA(rel.sha)}</span>
            {rel.bump && <> · {rel.bump} bump{rel.notes_source === "agent" ? " proposed by the release agent" : ""}</>}
            {" · "}created {formatWhen(rel.created_at)}
          </span>
        }
        actions={<StatusBadge status={rel.status} />}
      />
      {stale && <Alert tone="warn">Could not refresh the release: {stale}. Showing what loaded last.</Alert>}
      {gates.map((g) => <GateBanner key={g.step_run_id} gate={g} />)}
      {(rel.reason || rel.bug_issue_ref) && (
        <Alert tone={rel.status === "succeeded" ? "warn" : "bad"}>
          <TriangleAlertIcon className="size-4" />
          <div className="min-w-0 space-y-1 [overflow-wrap:anywhere]">
            {rel.reason && <p>{rel.reason}</p>}
            {rel.bug_issue_ref && (
              <p className="flex flex-wrap items-baseline gap-x-1.5">
                Bug issue{bugIssue ? <IssueLink issueKey={bugIssue.key} title={bugIssue.title} /> : null}
                <a href={rel.bug_issue_ref} target="_blank" rel="noreferrer" className="inline-flex min-h-6 items-center gap-1 link">
                  {bugIssue ? "on the provider" : rel.bug_issue_ref}<ExternalLinkIcon className="size-3" />
                </a>
              </p>
            )}
          </div>
        </Alert>
      )}

      <Card className="space-y-2.5 px-3.5 py-3" role="region" aria-label="Stages">
        <h2 className="display text-[15px]">Stages</h2>
        <Rail value={progress.value} state={progress.state} label={`${Math.round(progress.value)} percent of the stages done`} />
        <Pipeline stages={stages} details={details} checking={approvals.isPending && isLive(rel.status)} />
        {rel.deployments.length === 0 && (
          <p className="text-[13px] text-muted-fg">
            {gates.length > 0 ? "No stage deployed yet; the first one waits for you." : isLive(rel.status) ? "No stage deployed yet." : "No stage was deployed."}
          </p>
        )}
        {rel.deployments.length > 0 && (
          <div className="divide-y divide-line border-t border-line">
            {rel.deployments.map((d) => <DeploymentRow key={d.stage} d={d} repo={several ? d.repo : undefined} />)}
          </div>
        )}
      </Card>

      <div className="grid items-start gap-4 lg:grid-cols-[minmax(0,1.35fr)_minmax(0,1fr)]">
        <div className="min-w-0 space-y-4">
          {versions.length > 0
            ? versions.map((v, n) => <NotesCard key={v.repo} notes={v.notes} source={v.notes_source} repo={several ? v.repo : undefined} version={v.version} issues={rel.issue_details} live={isLive(rel.status)} showIssues={n === versions.length - 1} />)
            : <NotesCard notes={rel.notes} source={rel.notes_source} issues={rel.issue_details} live={isLive(rel.status)} showIssues />}
        </div>

        <Card className="px-3.5 py-3" role="region" aria-label="Details">
          <h2 className="display mb-2 text-[15px]">Details</h2>
          <dl className="grid grid-cols-[minmax(96px,auto)_minmax(0,1fr)] gap-x-3.5 gap-y-1.5 text-[13.5px] max-sm:grid-cols-1 max-sm:gap-y-0 max-sm:[&_dd]:mb-1.5">
            {versions.length > 0
              ? <>
                {versions.map((v) => (
                  <Row key={v.repo} label={several ? repoShortName(v.repo) : "Version"}>
                    {versionText({ status: rel.status, version: v.version, provider_release_url: v.provider_release_url, publish_error: v.publish_error })}
                    {v.provider_release_url && <ProviderLink url={v.provider_release_url} />}
                  </Row>
                ))}
                {unchanged.map((repo) => <Row key={repo} label={repoShortName(repo)}><span className="text-muted-fg">no change since its last version</span></Row>)}
              </>
              : <>
                <Row label="Version">{versionText(rel)}</Row>
                <Row label="Published">{rel.provider_release_url ? <ProviderLink url={rel.provider_release_url} /> : <span className="text-muted-fg">not yet</span>}</Row>
              </>}
            {repoCommits(rel).length > 1
              ? repoCommits(rel).map((c) => (
                <Row key={c.repo} label="Commit">
                  <span className="block text-xs text-muted-fg [overflow-wrap:anywhere]">{c.repo}{c.primary ? " (primary)" : ""}</span>
                  <span className="mono text-xs [overflow-wrap:anywhere]" title={c.sha}>{shortSHA(c.sha)}</span>
                </Row>
              ))
              : <Row label="Commit"><span className="mono text-xs [overflow-wrap:anywhere]" title={rel.sha}>{shortSHA(rel.sha)}</span></Row>}
            <Row label="Project">{project ? <AppLink href={paths.board(project.key_prefix)} className="link">{rel.project}</AppLink> : rel.project}</Row>
            <Row label="Created"><span className="tnum" title={formatWhen(rel.created_at)}>{shortDayTime(rel.created_at)}</span></Row>
            <Row label="Finished">{rel.finished_at ? <span className="tnum" title={formatWhen(rel.finished_at)}>{shortDayTime(rel.finished_at)}</span> : <span className="text-muted-fg">—</span>}</Row>
            {rel.runs.length > 0 && (
              <Row label="Release agent">
                <ul className="m-0 list-none space-y-1.5 p-0">
                  {rel.runs.map((r) => (
                    <li key={r.id}>
                      <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                        <AppLink href={paths.run(r.id)} className="link" title={`Run of ${formatWhen(r.created_at)}`}>run {shortID(r.id)}</AppLink>
                        <span className="tnum text-muted-fg">· {usd(r.cost_usd)}</span>
                        <StatusBadge status={r.status} />
                      </span>
                      <span className="mono block text-xs [overflow-wrap:anywhere] text-muted-fg">{r.steps.length ? r.steps.join(", ") : "no steps yet"}</span>
                    </li>
                  ))}
                </ul>
                {rel.runs.length > 1 && <span className="tnum text-xs text-muted-fg" title="the release agent's cost">{usd(rel.cost_usd)} in all</span>}
              </Row>
            )}
          </dl>
        </Card>
      </div>
    </div>
  );
}

// stageWords is what a stage's badge says after its name: when it was verified,
// or its state.
function stageWords(status: string, d: Deployment | undefined): string {
  if (status === "awaiting_human") return "waiting for you";
  const v = d && verificationsOf(d)[0];
  if (status === "succeeded" && v && verificationState(v) === "succeeded" && d?.finished_at) return `verified ${clockTime(d.finished_at)}`;
  return statusLabel(status);
}

function ProviderLink({ url }: { url: string }) {
  return (
    <a href={url} target="_blank" rel="noreferrer" className="ml-1.5 inline-flex min-h-6 items-center gap-1 link">
      provider release<ExternalLinkIcon className="size-3" />
    </a>
  );
}

// Inline sets `code` spans of release notes in the mono face.
function Inline({ text }: { text: string }) {
  return <>{text.split(/(`[^`]+`)/).map((p, i) => (p.startsWith("`") && p.endsWith("`") && p.length > 2 ? <code key={i} className="mono text-[12.5px]">{p.slice(1, -1)}</code> : p))}</>;
}

// NotesCard is the release's notes (D186, one per repository when it has
// several) and, below the last, the issues the release holds.
function NotesCard({ notes, source, repo, version, issues, live, showIssues }: {
  notes?: string; source?: string; repo?: string; version?: string; issues: ReleaseDetail["issue_details"]; live: boolean; showIssues: boolean;
}) {
  const lines = notes ? notesLines(notes) : [];
  const bullets = lines.filter((l) => l.bullet);
  return (
    <Card className="px-3.5 py-3" role="region" aria-label={repo ? `Release notes of ${repo}` : "Release notes"}>
      <h2 className="display text-[15px]">Release notes{repo && <span className="ml-2 text-xs font-normal text-muted-fg [overflow-wrap:anywhere]">{repo}{version ? ` ${version}` : ""}</span>}</h2>
      {notes && notesSourceText(source) && <p className="text-[12.5px] text-muted-fg">{notesSourceText(source)}</p>}
      {lines.length === 0 && <p className="mt-2 text-[13px] text-muted-fg">{live ? "Not written yet." : "None."}</p>}
      {lines.length > 0 && (
        <div className="mt-2 space-y-1.5 text-[13.5px] [overflow-wrap:anywhere]">
          {lines.filter((l) => !l.bullet).map((l, i) => <p key={i} className="m-0"><Inline text={l.text} /></p>)}
          {bullets.length > 0 && <ul className="m-0 list-disc space-y-1 pl-[18px]">{bullets.map((l, i) => <li key={i}><Inline text={l.text} /></li>)}</ul>}
        </div>
      )}
      {showIssues && (
        <>
          <div className="field-label mt-3 mb-1 flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5">
            <span>Issues in this release</span>
            {issues.length > 0 && <span className="tnum text-muted-fg normal-case">{proofSummary(issues.map((i) => i.proof))}</span>}
          </div>
          {issues.length === 0 && <p className="text-[13px] text-muted-fg">None merged by Frankie.</p>}
          {issues.length > 0 && (
            <ul className="m-0 list-none space-y-2.5 p-0 text-[13.5px]">
              {issues.map((i) => (
                <li key={i.key} className="space-y-1.5">
                  <span className="flex flex-wrap items-baseline gap-x-2 [overflow-wrap:anywhere]">
                    <IssueLink issueKey={i.key} />
                    <span>{i.title}</span>
                    <StatusBadge status={i.status} className="shrink-0" />
                  </span>
                  <ProofCard proof={i.proof} />
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </Card>
  );
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-muted-fg">{label}</dt>
      <dd className="m-0 min-w-0 [overflow-wrap:anywhere]">{children}</dd>
    </>
  );
}

// GateBanner is the human gate before a stage (D139), decided in place.
function GateBanner({ gate }: { gate: Approval }) {
  const expiry = expiresIn(gate.expires_at);
  return (
    <section aria-label={`${gate.step} gate`} className="border-l-[3px] border-warn bg-warn-soft outline -outline-offset-1 outline-warn/30">
      <div className="px-4 py-3 text-[13px]">
        <h2 className="display text-[15px]">{gate.step.charAt(0).toUpperCase() + gate.step.slice(1)} waits for you</h2>
        <p className="text-muted-fg [overflow-wrap:anywhere]">{gate.reason}</p>
        <p className="mt-1 text-xs text-muted-fg">
          {expiry === "expired" ? "The gate has expired." : `The gate expires in ${expiry}.`}
        </p>
      </div>
      <div className="border-t border-warn/30 px-4 py-3"><GateDecision approval={gate} /></div>
    </section>
  );
}

// DeploymentRow is one stage in the stages plate: its driver and outcome, why
// it ended as it did, and how its verification ended with the failed tests and
// the issues they are tagged with.
function DeploymentRow({ d, repo }: { d: Deployment; repo?: string }) {
  const vs = verificationsOf(d);
  return (
    <div className="space-y-2 py-2.5 first:pt-3">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <h3 className="flex flex-wrap items-baseline gap-x-2 text-[13.5px] font-semibold">
            <span className="mono [overflow-wrap:anywhere]">{d.stage}</span>
            <span className="text-xs font-normal text-muted-fg">{d.driver}</span>
            {repo && <span className="text-xs font-normal text-muted-fg [overflow-wrap:anywhere]" title="the repository whose commit this stage deploys">{repo}</span>}
          </h3>
          <p className="tnum text-[12.5px] text-muted-fg">
            {d.started_at ? `started ${formatWhen(d.started_at)}` : "not started"}
            {d.finished_at && `, finished ${formatWhen(d.finished_at)}`}
          </p>
        </div>
        <StatusBadge status={d.status} />
      </div>
      {(d.reason || vs.length > 0 || notDeployedText(d)) && (
        <div className="space-y-2 text-[13px]">
          {d.reason && <p className="m-0 [overflow-wrap:anywhere]">{d.reason}</p>}
          {notDeployedText(d) && <p className="m-0 text-muted-fg [overflow-wrap:anywhere]">{notDeployedText(d)}</p>}
          {vs.map((v, i) => (
            <div key={v.flag_state ?? i} className="space-y-2">
              <p className="m-0 flex flex-wrap items-center gap-2">
                <StatusBadge status={verificationState(v)} label={verificationState(v) === "skipped" ? "no verification" : `verification ${verificationState(v)}`} />
                {flagStateText(v) && <span className="mono text-xs text-muted-fg">{flagStateText(v)}</span>}
                <span className="tnum font-medium [overflow-wrap:anywhere]">{verificationText(v)}</span>
              </p>
              {v.failures && v.failures.length > 0 && (
                <ul className="m-0 list-none divide-y divide-line border border-line p-0" aria-label={v.flag_state ? `Failed tests with the flags ${v.flag_state}` : "Failed tests"}>
                  {v.failures.map((f, n) => (
                    <li key={n} className="space-y-1 px-3 py-2">
                      <div className="flex flex-wrap items-baseline gap-x-2">
                        <span className="mono text-xs text-bad [overflow-wrap:anywhere]">{f.test}</span>
                        {f.issueKeys?.map((k) => <IssueLink key={k} issueKey={k} />)}
                      </div>
                      {f.message && <pre className="mono m-0 bg-code px-2 py-1 text-xs whitespace-pre-wrap [overflow-wrap:anywhere]">{f.message}</pre>}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
