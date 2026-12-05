import { ExternalLinkIcon } from "lucide-react";
import { IssueLink } from "@/components/app/IssueLink";
import { EvidenceThumb } from "@/components/app/verify-evidence";
import { Badge, type BadgeTone } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { evidenceOf, issueLink, shownFindings, type Evidence, type FindingRow, type Journey, type ShownFinding, type Uncovered, type VerifyReport } from "@/verify";
import { statusTone } from "@/status";

const severityTone: Record<string, BadgeTone> = { high: "bad", medium: "warn", low: "neutral" };

// Journeys are the user journeys the verifier walked and how each ended.
export function Journeys({ journeys }: { journeys: Journey[] }) {
  return (
    <Card>
      <CardHeader><CardTitle>Journeys</CardTitle><span className="tnum text-xs text-muted-fg">{journeys.length}</span></CardHeader>
      <Table className="max-md:block">
        <TableHeader className="text-xs2 uppercase tracking-wider max-md:hidden">
          <TableRow className="hover:bg-transparent">
            <TableHead>Feature</TableHead><TableHead>Journey</TableHead><TableHead>Result</TableHead><TableHead>Notes</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className="max-md:block">
          {journeys.map((j, i) => (
            <TableRow key={i} className="max-md:flex max-md:flex-wrap max-md:items-center max-md:gap-x-3 max-md:gap-y-1 max-md:px-3 max-md:py-2.5">
              <TableCell className="whitespace-normal max-md:order-0 max-md:p-0"><span className="mono text-xs">{j.feature}</span></TableCell>
              <TableCell className="whitespace-normal [overflow-wrap:anywhere] max-md:order-1 max-md:basis-full max-md:p-0">{j.journey}</TableCell>
              <TableCell className="max-md:order-0 max-md:ml-auto max-md:p-0"><Badge tone={statusTone(j.status)}>{j.status}</Badge></TableCell>
              <TableCell className="whitespace-normal text-muted-fg [overflow-wrap:anywhere] max-md:order-2 max-md:basis-full max-md:p-0">{j.notes}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Card>
  );
}

// Findings are the problems the run reported, each with what it did about it
// (opened an issue or commented on the open one), its steps and its evidence.
export function Findings({ report, rows, evidence }: { report: VerifyReport | null; rows: FindingRow[]; evidence: Evidence[] }) {
  const shown = shownFindings(report, rows);
  return (
    <section aria-label="Findings" className="space-y-3">
      <h2 className="display text-[14px]">Findings <span className="tnum text-xs font-normal text-muted-fg">{shown.length}</span></h2>
      <ul className="space-y-3">
        {shown.map((s) => <li key={s.fingerprint}><FindingCard shown={s} evidence={evidence} /></li>)}
      </ul>
    </section>
  );
}

function FindingCard({ shown: s, evidence }: { shown: ShownFinding; evidence: Evidence[] }) {
  const f = s.finding;
  const cited = evidenceOf(f, evidence);
  return (
    <Card aria-label={s.title} className="space-y-3 px-4 py-3 text-[13px]">
      <div className="flex flex-wrap items-start justify-between gap-x-3 gap-y-1">
        <h3 className="min-w-0 flex-1 text-[14px] font-semibold [overflow-wrap:anywhere]">{s.title}</h3>
        <div className="flex flex-wrap items-center gap-2">
          {f && <Badge tone={severityTone[f.severity] ?? "neutral"}>{f.severity}</Badge>}
          <FindingIssue row={s.row} />
        </div>
      </div>
      {f && (
        <>
          <p className="text-xs text-muted-fg"><span className="mono">{f.feature}</span> · {f.journey}</p>
          {f.steps.length > 0 && (
            <ol className="list-decimal space-y-0.5 pl-5 [overflow-wrap:anywhere]">{f.steps.map((st, i) => <li key={i}>{st}</li>)}</ol>
          )}
          <dl className="grid gap-2 sm:grid-cols-2">
            <div className="min-w-0"><dt className="text-xs2 tracking-wider text-muted-fg uppercase">Expected</dt><dd className="[overflow-wrap:anywhere]">{f.expected}</dd></div>
            <div className="min-w-0"><dt className="text-xs2 tracking-wider text-muted-fg uppercase">Actual</dt><dd className="[overflow-wrap:anywhere]">{f.actual}</dd></div>
          </dl>
        </>
      )}
      {cited.length > 0 && (
        <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Evidence">
          {cited.map((e) => <EvidenceThumb key={e.id} evidence={e} />)}
        </div>
      )}
    </Card>
  );
}

// FindingIssue says what the run did with a finding and links the issue.
function FindingIssue({ row }: { row: FindingRow | undefined }) {
  if (!row) return <span className="text-xs text-muted-fg">not filed yet</span>;
  const link = issueLink(row);
  return (
    <span className="flex flex-wrap items-center gap-x-2 text-xs">
      <span className="text-muted-fg">{row.action === "opened" ? "opened" : "commented on"}</span>
      {link?.kind === "issue" && <IssueLink issueKey={link.key} />}
      {link?.kind === "external" && (
        <a href={link.href} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline [overflow-wrap:anywhere]">{link.label}<ExternalLinkIcon className="size-3" /></a>
      )}
      {!link && row.issue_ref && <span className="mono">{row.issue_ref}</span>}
      {!link && !row.issue_ref && <span className="text-muted-fg">an issue, syncing</span>}
    </span>
  );
}

// UncoveredList is what the verifier could not cover and why: the reason an
// inconclusive run is not a pass.
export function UncoveredList({ uncovered }: { uncovered: Uncovered[] }) {
  return (
    <Card>
      <CardHeader><CardTitle>Not covered</CardTitle><span className="tnum text-xs text-muted-fg">{uncovered.length}</span></CardHeader>
      <CardContent>
        <ul className="space-y-1.5 text-[13px]">
          {uncovered.map((u, i) => (
            <li key={i} className="[overflow-wrap:anywhere]"><span className="mono text-xs">{u.feature}</span> <span className="text-muted-fg">{u.reason}</span></li>
          ))}
        </ul>
      </CardContent>
    </Card>
  );
}
