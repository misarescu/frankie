import { useQuery } from "@tanstack/react-query";
import { FlagIcon, UserCheckIcon } from "lucide-react";
import { useResumeFlagRollout } from "@/api/mutations";
import { flagsQuery, meQuery } from "@/api/queries";
import { AppLink } from "@/components/app/AppLink";
import { canOperate, effectiveRole } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { IssueLink } from "@/components/app/IssueLink";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge, type BadgeTone } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { projectCrumb } from "@/crumbs";
import { ago, formatWhen } from "@/format";
import { canResume, cleanupIssue, rolloutProgress, rolloutStatus, stateLabel, stateTone, type Flag, type StepProgress } from "@/flags";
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

  const header = <PageHeader title="Flags" sub="feature flags decide who sees what a release deployed; each is named by the issue that built it" />;
  if (flags.isPending) return <div className="space-y-5">{header}<LoadingState rows={3} /></div>;
  if (flags.isError && !flags.data) {
    return <div className="space-y-5">{header}<ErrorState error={flags.error} what="the flags" onRetry={() => void flags.refetch()} /></div>;
  }
  const { enabled, flags: list } = flags.data;

  return (
    <div className="space-y-5">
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
          <FlagsTable flags={list} project={project.key_prefix} />
          <ul className="space-y-3 md:hidden">
            {list.map((f) => <li key={f.key}><FlagCard flag={f} project={project.key_prefix} /></li>)}
          </ul>
        </>
      )}
    </div>
  );
}

const stepTone: Record<StepProgress["status"], BadgeTone> = { done: "ok", waiting: "warn", next: "primary", later: "neutral" };
const stepWord: Record<StepProgress["status"], string> = { done: "reached", waiting: "waiting for approval", next: "next", later: "later" };

// Rollout is a flag's state and how its rollout stands: its steps as a progress
// row, the gate it waits at (decided in the inbox), why it is held, and the
// member's button to resume it (D161).
function Rollout({ flag, project }: { flag: Flag; project: string }) {
  const me = useQuery(meQuery());
  const resume = useResumeFlagRollout();
  const status = rolloutStatus(flag);
  const progress = rolloutProgress(flag);
  return (
    <div className="space-y-2">
      <Badge tone={stateTone(flag.state)}>{stateLabel(flag)}</Badge>
      {progress.length > 0 && (
        <ol aria-label={`Rollout steps of ${flag.key}`} className="flex flex-wrap items-center gap-1">
          {progress.map((p, i) => (
            <li key={i}>
              <Badge tone={stepTone[p.status]} title={`${p.label}: ${stepWord[p.status]}${p.approval ? ", a person approves it" : ""}`}
                aria-label={`${p.label}: ${stepWord[p.status]}`}>
                {p.approval && <UserCheckIcon className="size-3" aria-hidden />}{p.label}
              </Badge>
            </li>
          ))}
        </ol>
      )}
      {flag.gate && (
        <div className="text-xs">
          <span className="text-warn">Waiting for a person to approve the rollout to {flagStepWords(flag.gate.step)}. </span>
          <AppLink href={paths.approvals("gate")} className="text-primary hover:underline">Approve in the inbox</AppLink>
        </div>
      )}
      {status === "running" && <div className="text-xs text-muted-fg">The rollout is moving the flag.</div>}
      {flag.held_reason && <div className="text-xs text-warn [overflow-wrap:anywhere]">Held: {flag.held_reason}</div>}
      {canResume(flag) && canOperate(effectiveRole(me.data, project)) && (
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
  return (
    <span className="tnum">
      <time dateTime={flag.at_full_since} title={formatWhen(flag.at_full_since)}>{formatWhen(flag.at_full_since)}</time>
      <span className="text-muted-fg"> ({ago(flag.at_full_since)})</span>
    </span>
  );
}

// Cleanup is the issue that removes the flag, once Frankie opened it (D163).
function Cleanup({ flag }: { flag: Flag }) {
  const c = cleanupIssue(flag);
  if (c.kind === "issue") return <IssueLink issueKey={c.key} title={`Remove flag ${flag.key}`} className="font-semibold [overflow-wrap:anywhere]" />;
  if (c.kind === "external") {
    return <a href={c.href} target="_blank" rel="noreferrer" className="underline-offset-2 hover:underline">Opened, syncing</a>;
  }
  return <span className="text-muted-fg">none yet</span>;
}
function FlagsTable({ flags, project }: { flags: Flag[]; project: string }) {
  return (
    <Card className="hidden overflow-hidden md:block">
      <Table>
        <TableHeader className="text-xs2 uppercase tracking-wider">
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
              <TableCell className="align-top"><span className="mono font-medium">{f.key}</span></TableCell>
              <TableCell className="align-top whitespace-normal"><Rollout flag={f} project={project} /></TableCell>
              <TableCell className="align-top whitespace-normal"><IssueLink issueKey={f.issue_key} title={f.issue_title} className="font-semibold [overflow-wrap:anywhere]" /></TableCell>
              <TableCell className="align-top whitespace-nowrap"><AtFull flag={f} /></TableCell>
              <TableCell className="align-top whitespace-normal"><Cleanup flag={f} /></TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Card>
  );
}

// FlagCard is a flag at phone width, where the table does not fit.
function FlagCard({ flag: f, project }: { flag: Flag; project: string }) {
  return (
    <Card className="space-y-2 px-4 py-3 text-[13px]">
      <div className="flex items-start justify-between gap-2">
        <span className="mono font-medium [overflow-wrap:anywhere]">{f.key}</span>
      </div>
      <Rollout flag={f} project={project} />
      <IssueLink issueKey={f.issue_key} title={f.issue_title} className="font-semibold [overflow-wrap:anywhere]" />
      <div className="text-xs text-muted-fg">At everyone since: <AtFull flag={f} /></div>
      <div className="text-xs text-muted-fg">Cleanup: <Cleanup flag={f} /></div>
    </Card>
  );
}
