import { useQuery } from "@tanstack/react-query";
import { FlagIcon } from "lucide-react";
import { useResumeFlagRollout } from "@/api/mutations";
import { flagsQuery, meQuery, projectSettingsQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { can } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { IssueLink } from "@/components/app/IssueLink";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Rail } from "@/components/ui/progress";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { projectCrumb } from "@/crumbs";
import { shortDay } from "@/dates";
import { ago, formatWhen } from "@/format";
import { canResume, cleanupDue, cleanupIssue, rolloutProgress, rolloutRail, rolloutStatus, rolloutValue, stateLabel, type Flag, type StepProgress } from "@/flags";
import { flagStepWords } from "@/inbox";
import { paths } from "@/paths";

// FlagsPage lists a project's feature flags (D159): who sees each feature,
// the issue that named it and, once it reaches everyone, since when, which
// starts its cleanup clock (D154). Each flag shows its rollout (D161): the
// steps it moves through, the gate it waits at, why it is held and, for a
// member, a button to resume it.
export function FlagsPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Flags" }]);
  const flags = useQuery(flagsQuery(project.key_prefix));
  const cleanupDays = useQuery(projectSettingsQuery(project.key_prefix)).data?.flagCleanupDays;

  const header = <PageHeader title="Flags" sub={`${project.name} · feature flags, their rollout and cleanup`} />;
  if (flags.isPending) return <div className="space-y-3.5">{header}<LoadingState rows={3} /></div>;
  if (flags.isError && !flags.data) {
    return <div className="space-y-3.5">{header}<ErrorState error={flags.error} what="the flags" onRetry={() => void flags.refetch()} /></div>;
  }
  const { enabled, flags: list } = flags.data;

  return (
    <div className="space-y-3.5">
      {header}
      {flags.isError && <Alert tone="warn">Could not refresh the flags: {flags.error.message}. Showing what loaded last.</Alert>}
      {list.length === 0 ? (
        <EmptyState icon={<FlagIcon className="size-6" />} title={enabled ? "No flags yet" : "This project does not use feature flags"}>
          {enabled
            ? "A flag appears here once a release introduces the feature an issue put behind it."
            : "Turn them on with flags: {enabled: true} in .factory/config.yaml, when the project starts: issues that start before then have no flag."}
        </EmptyState>
      ) : (
        <>
          <FlagsTable flags={list} project={project.key_prefix} cleanupDays={cleanupDays} />
          <ul className="space-y-3 md:hidden">
            {list.map((f) => <li key={f.key}><FlagCard flag={f} project={project.key_prefix} cleanupDays={cleanupDays} /></li>)}
          </ul>
        </>
      )}
    </div>
  );
}

const stepWord: Record<StepProgress["status"], string> = { done: "reached", waiting: "waiting for approval", next: "next", later: "later" };

// Rollout is how a flag's rollout stands (the mock's): a rail of the steps it
// reached, and under it where it waits or why it is held, with the member's
// button to resume it (D161). The steps themselves are named for assistive
// technology and in the rail's tooltip.
function Rollout({ flag, project }: { flag: Flag; project: string }) {
  const me = useQuery(meQuery());
  const resume = useResumeFlagRollout();
  const status = rolloutStatus(flag);
  const progress = rolloutProgress(flag);
  const value = rolloutValue(flag);
  const steps = progress.map((p) => `${p.label}: ${stepWord[p.status]}${p.approval ? ", a person approves it" : ""}`).join("; ");
  return (
    <div className="max-w-[290px] min-w-[160px] space-y-1.5">
      <Rail value={value} state={rolloutRail(flag)} label={`Rollout of ${flag.key}: ${value} percent of its steps reached`} title={steps || undefined} />
      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-[12.5px] text-muted-fg">
        {flag.gate
          ? <><span>{flagStepWords(flag.gate.step)} ·</span><AppLink href={paths.approvals("gate")} className="link">Approve in the inbox</AppLink></>
          : status === "held"
            ? <><span>held at {stateLabel(flag).toLowerCase()} ·</span><Badge tone="warn">held</Badge></>
            : status === "done" || flag.state === "full"
              ? <span>everyone</span>
              : status === "running"
                ? <span>moving the flag</span>
                : <span>{stateLabel(flag).toLowerCase()}</span>}
      </div>
      {progress.length > 0 && (
        <ol className="sr-only" aria-label={`Rollout steps of ${flag.key}`}>
          {progress.map((p, i) => <li key={i}>{p.label}: {stepWord[p.status]}{p.approval ? ", a person approves it" : ""}</li>)}
        </ol>
      )}
      {flag.held_reason && <div className="text-xs text-warn [overflow-wrap:anywhere]">Held: {flag.held_reason}</div>}
      {canResume(flag) && can(me.data, project, "gates.releases") && (
        <div>
          <Button size="sm" variant="outline" disabled={resume.isPending} onClick={() => resume.mutate({ project, key: flag.key })}>
            {resume.isPending ? "Starting…" : status === "held" ? "Resume rollout" : "Start rollout"}
          </Button>
          <WriteError error={resume.error} what="resume the rollout" className="mt-1" />
        </div>
      )}
    </div>
  );
}

function AtFull({ flag }: { flag: Flag }) {
  if (!flag.at_full_since) return <span className="text-muted-fg">not yet</span>;
  return <time dateTime={flag.at_full_since} title={`${formatWhen(flag.at_full_since)} (${ago(flag.at_full_since)})`}>{shortDay(flag.at_full_since)}</time>;
}

// Cleanup is when the issue that removes the flag opens and, once Frankie
// opened it, that issue (D163).
function Cleanup({ flag, days }: { flag: Flag; days?: number }) {
  const c = cleanupIssue(flag);
  const due = cleanupDue(flag, days);
  const issue = c.kind === "issue"
    ? <span title={`Remove flag ${flag.key}`}><IssueLink issueKey={c.key} /></span>
    : c.kind === "external" ? <a href={c.href} target="_blank" rel="noreferrer" className="link">Opened, syncing</a> : null;
  if (!due && !issue) return <span className="text-muted-fg">—</span>;
  return <span>{due}{due && issue && " · "}{issue}</span>;
}

function FlagsTable({ flags, project, cleanupDays }: { flags: Flag[]; project: string; cleanupDays?: number }) {
  return (
    <Card className="hidden overflow-hidden md:block">
      <Table>
        <TableHeader className="field-label">
          <TableRow className="hover:bg-transparent">
            <TableHead>Flag</TableHead>
            <TableHead>Rollout</TableHead>
            <TableHead>Issue</TableHead>
            <TableHead>At everyone since</TableHead>
            <TableHead>Cleanup</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {flags.map((f) => (
            <TableRow key={f.key}>
              <TableCell className="align-top"><span className="font-bold">{f.key}</span></TableCell>
              <TableCell className="align-top whitespace-normal"><Rollout flag={f} project={project} /></TableCell>
              <TableCell className="align-top whitespace-normal"><span title={f.issue_title}><IssueLink issueKey={f.issue_key} /></span></TableCell>
              <TableCell className="align-top whitespace-nowrap"><AtFull flag={f} /></TableCell>
              <TableCell className="align-top whitespace-normal"><Cleanup flag={f} days={cleanupDays} /></TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Card>
  );
}

// FlagCard is a flag at phone width, where the table does not fit.
function FlagCard({ flag: f, project, cleanupDays }: { flag: Flag; project: string; cleanupDays?: number }) {
  return (
    <Card className="space-y-2 px-4 py-3 text-[13px]">
      <div className="flex items-start justify-between gap-2">
        <span className="font-bold [overflow-wrap:anywhere]">{f.key}</span>
      </div>
      <Rollout flag={f} project={project} />
      <div className="flex flex-wrap items-baseline gap-x-2 text-xs"><IssueLink issueKey={f.issue_key} /><span className="text-muted-fg [overflow-wrap:anywhere]">{f.issue_title}</span></div>
      <div className="text-xs text-muted-fg">At everyone since: <AtFull flag={f} /></div>
      <div className="text-xs text-muted-fg">Cleanup: <Cleanup flag={f} days={cleanupDays} /></div>
    </Card>
  );
}
