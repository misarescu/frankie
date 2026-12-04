import { useQuery } from "@tanstack/react-query";
import { CheckIcon, ExternalLinkIcon, FlagIcon, FolderGitIcon, GitBranchPlusIcon, GitPullRequestIcon, ListTreeIcon, PlayIcon, PlusIcon, RotateCwIcon, SquareIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useCancelIssue, useCompleteIssue, useRetryIssue, useStartIssues, useStartPlan, useStartSplit, useStopIssues } from "@/api/mutations";
import { meQuery, projectsQuery } from "@/api/queries";
import { can, issueProject } from "@/auth";
import { sourceLabel } from "@/activity";
import { IssueLink } from "@/components/app/IssueLink";
import { NewIssueDialog } from "@/components/app/new-issue-dialog";
import { useWindows } from "@/components/app/windows";
import { StartReplyPanel } from "@/components/app/StartReplyPanel";
import { WriteError } from "@/components/app/states";
import { StatusBadge } from "@/components/app/StatusBadge";
import { TypeIcon } from "@/components/app/TypeIcon";
import { Alert } from "@/components/ui/alert";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { formatWhen } from "@/format";
import { toast } from "@/components/ui/toast";
import { canWriteIssues, relationsSupported } from "@/issue-write";
import { isFinished, issueActions, type CloseReply, type IssueDetail, type StartReply } from "@/issues";
import { planBlocker, splitBlocker } from "@/plan";

// CancelDialog cancels the issue and everything unfinished under it, with a
// reason that is also posted on the provider issues (D70, D71).
function CancelDialog({ issue, close, onClosed }: {
  issue: IssueDetail; close: () => void; onClosed: (r: CloseReply) => void;
}) {
  const [reason, setReason] = useState("");
  const m = useCancelIssue();
  const parent = issue.children.length > 0;
  return (
    <Dialog open onOpenChange={(o) => { if (!o && !m.isPending) close(); }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Cancel {issue.key}</DialogTitle>
          <DialogDescription>
            {parent ? "It and every unfinished issue under it move" : "It moves"} to canceled, and Frankie closes the GitHub
            {parent ? " issues" : " issue"} as not planned, with this reason. A run in progress has to end first.
          </DialogDescription>
        </DialogHeader>
        <Textarea aria-label="Why is it canceled?" placeholder="Why is it canceled? (posted on GitHub)" rows={3} maxLength={2000}
          value={reason} disabled={m.isPending} onChange={(e) => setReason(e.target.value)} />
        <WriteError error={m.error} />
        <DialogFooter>
          <Button variant="outline" disabled={m.isPending} onClick={close}>Keep it</Button>
          <Button variant="destructive" disabled={m.isPending || reason.trim() === ""}
            onClick={() => m.mutate({ key: issue.key, reason }, {
              onSuccess: (r) => { onClosed(r); close(); toast(`Canceled ${issue.key}.`); },
            })}>
            <XIcon className="size-3.5" />Cancel issue
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// CompleteDialog confirms completing a parent whose issues are all finished (D70).
function CompleteDialog({ issue, close, onClosed }: {
  issue: IssueDetail; close: () => void; onClosed: (r: CloseReply) => void;
}) {
  const m = useCompleteIssue();
  return (
    <AlertDialog open onOpenChange={(o) => { if (!o && !m.isPending) close(); }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Complete {issue.key}?</AlertDialogTitle>
          <AlertDialogDescription>It moves to merged, and Frankie closes its GitHub issue as completed.</AlertDialogDescription>
        </AlertDialogHeader>
        <WriteError error={m.error} />
        <AlertDialogFooter>
          <AlertDialogCancel disabled={m.isPending}>Keep it open</AlertDialogCancel>
          <Button disabled={m.isPending}
            onClick={() => m.mutate(issue.key, { onSuccess: (r) => { onClosed(r); close(); toast(`Completed ${issue.key}.`); } })}>
            <CheckIcon className="size-3.5" />Complete
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

// StopDialog stops the issue's run (D226); it goes back to ready.
function StopDialog({ issue, close }: { issue: IssueDetail; close: () => void }) {
  const stop = useStopIssues();
  return (
    <AlertDialog open onOpenChange={(o) => { if (!o && !stop.isPending) close(); }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Stop {issue.key}?</AlertDialogTitle>
          <AlertDialogDescription>
            Its run is canceled, and what the agent pushed stays on its branch. It goes back to ready and waits until someone starts it again.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <WriteError error={stop.error} />
        <AlertDialogFooter>
          <AlertDialogCancel disabled={stop.isPending}>Keep it running</AlertDialogCancel>
          <Button
            variant="destructive"
            disabled={stop.isPending}
            onClick={() => stop.mutate([issue.key], { onSuccess: () => { close(); toast(`Stopped ${issue.key}.`); } })}
          >
            <SquareIcon className="size-3.5" />Stop
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

// IssueHeader is the top of an issue's page: its type, key and source, its
// title and status, and only the actions that do something now (D72), with
// what the issue waits for when there is nothing to do.
export function IssueHeader({ issue }: { issue: IssueDetail }) {
  const me = useQuery(meQuery());
  // Starting, retrying, completing and canceling are issues.run; writing sub-issues and planning are issues.write.
  const runnable = can(me.data, issueProject(issue.key), "issues.run");
  const writable = can(me.data, issueProject(issue.key), "issues.write");
  const actions = issueActions(issue);
  const start = useStartIssues();
  const retry = useRetryIssue();
  const [reply, setReply] = useState<StartReply | null>(null);
  // What a cancel or complete closed besides the issue: the unfinished
  // issues under a parent.
  const [closed, setClosed] = useState<CloseReply | null>(null);
  const windows = useWindows();
  // "Add sub-issue" writes an issue under this one (D174); any unfinished issue
  // that is not running may hold one, whatever its type label (D214).
  const projects = useQuery(projectsQuery());
  const project = projects.data?.find((p) => p.name === issue.project);
  const canAddChild = writable && !!project && canWriteIssues(project) && relationsSupported(project) && !!issue.source_ref &&
    issue.type !== "bug" && (issue.status === "draft" || issue.status === "ready");
  // "Plan" asks the planner to break an issue down into sub-issues (D178). It is
  // offered on an issue with none yet, and again on one that was planned.
  const plan = useStartPlan();
  const planned = issue.plan?.state === "rejected" || issue.runs.some((r) => r.workflow.startsWith("plan@"));
  const planable = (issue.children.length === 0 || planned) && issue.type !== "bug" && !isFinished(issue.status);
  const planBlock = planable ? planBlocker(issue, project) : null;
  const canPlan = writable && planable && !!project && planBlock === null;
  const planNote = writable && planable && issue.children.length > 0 && project && !relationsSupported(project) && (issue.status === "draft" || issue.status === "ready")
    ? "Planning is unavailable here: this git host cannot keep a parent or blockers on an issue, which a plan is made of."
    : null;
  // "Split across repositories" asks the planner to split an issue into one
  // sub-issue per repository of the project (D198).
  const split = useStartSplit();
  const splitBlock = issue.type !== "bug" && !isFinished(issue.status) ? splitBlocker(issue, project) : null;
  const canSplit = writable && issue.type !== "bug" && !isFinished(issue.status) && !!project && splitBlock === null;
  const splitAgain = issue.plan?.kind === "split" && issue.plan.state === "rejected";
  const busy = start.isPending || retry.isPending;
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-fg">
            <TypeIcon type={issue.type} />
            <span className="mono">{issue.key}</span>
            <span aria-hidden="true">·</span>
            {issue.type !== "issue" && <span>{issue.type}</span>}
            {issue.flag && (
              <>
                <span aria-hidden="true">·</span>
                <span className="inline-flex items-center gap-1" title="the feature flag this change ships behind">
                  <FlagIcon className="size-3 shrink-0" aria-hidden="true" />flag <span className="mono">{issue.flag}</span>
                </span>
              </>
            )}
            {issue.repository && (
              <>
                <span aria-hidden="true">·</span>
                <span className="inline-flex items-center gap-1" title="the repository this change is made in: its own workflow runs">
                  <FolderGitIcon className="size-3 shrink-0" aria-hidden="true" /><span className="mono">{issue.repository}</span>
                </span>
              </>
            )}
            {issue.source_ref && (
              <>
                <span aria-hidden="true">·</span>
                <a href={issue.source_ref} target="_blank" rel="noreferrer" className="inline-flex min-w-0 items-center gap-1 hover:text-fg [overflow-wrap:anywhere]">
                  {sourceLabel(issue.source_ref)}<ExternalLinkIcon className="size-3 shrink-0" aria-hidden="true" />
                </a>
              </>
            )}
          </div>
          <h1 className="display mt-1 text-[21px] leading-tight sm:text-2xl [overflow-wrap:anywhere]">
            {issue.title} <StatusBadge status={issue.status} className="ml-1 align-middle" />
          </h1>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {runnable && actions.start && (
            <Button disabled={busy} onClick={() => start.mutate([issue.key], { onSuccess: (r) => { setReply(r); toast(`Start requested: ${issue.key}.`); } })}>
              <PlayIcon className="size-3.5" />{actions.start}
            </Button>
          )}
          {runnable && actions.retry && (
            <Button disabled={busy} onClick={() => retry.mutate(issue.key, { onSuccess: () => toast(`Retrying ${issue.key}.`) })}>
              <RotateCwIcon className="size-3.5" />Retry
            </Button>
          )}
          {runnable && actions.complete && <Button variant="outline" onClick={() => windows.open("complete", (close) => <CompleteDialog issue={issue} close={close} onClosed={setClosed} />)}><CheckIcon className="size-3.5" />Complete</Button>}
          {canAddChild && (
            <Button variant="outline" onClick={() => project && windows.open("new-issue", (close) => (
              <NewIssueDialog project={project} close={close} parentKey={issue.key} defaultType={issue.type === "epic" ? "story" : issue.type === "story" ? "task" : "issue"} />
            ))}><PlusIcon className="size-3.5" />Add sub-issue</Button>
          )}
          {canPlan && (
            <Button variant="outline" disabled={plan.isPending}
              title="The planner proposes sub-issues with their blockers; you edit and approve them in Approvals"
              onClick={() => plan.mutate(issue.key, { onSuccess: () => toast(`The planner is breaking ${issue.key} down.`) })}>
              <ListTreeIcon className="size-3.5" />{planned ? "Plan again" : "Plan"}
            </Button>
          )}
          {canSplit && (
            <Button variant="outline" disabled={split.isPending}
              title="The planner proposes one sub-issue per repository, with the contract between them and how they depend on each other; you edit and approve it in Approvals"
              onClick={() => split.mutate(issue.key, { onSuccess: () => toast(`The planner is splitting ${issue.key} across repositories.`) })}>
              <GitBranchPlusIcon className="size-3.5" />{splitAgain ? "Split again" : "Split across repositories"}
            </Button>
          )}
          {actions.changeRequest && (
            <Button asChild variant="outline">
              <a href={actions.changeRequest} target="_blank" rel="noreferrer"><GitPullRequestIcon className="size-3.5" />Review change request</a>
            </Button>
          )}
          {runnable && actions.stop && <Button variant="destructive" onClick={() => windows.open("stop", (close) => <StopDialog issue={issue} close={close} />)}><SquareIcon className="size-3.5" />Stop…</Button>}
          {runnable && actions.cancel && <Button variant="destructive" onClick={() => windows.open("cancel", (close) => <CancelDialog issue={issue} close={close} onClosed={setClosed} />)}><XIcon className="size-3.5" />Cancel…</Button>}
        </div>
      </div>
      {actions.note && <p className="text-[13px] text-muted-fg">{actions.note}.</p>}
      {planNote && <p className="text-[13px] text-muted-fg">{planNote}</p>}
      <WriteError error={start.error ?? retry.error ?? plan.error ?? split.error} />
      {issue.stopped_at && !isFinished(issue.status) && (
        <Alert>
          <p className="[overflow-wrap:anywhere]">Stopped by {issue.stopped_by || "someone"} on {formatWhen(issue.stopped_at)}: it waits until someone starts it again.</p>
        </Alert>
      )}
      {reply && <StartReplyPanel reply={reply} onDismiss={() => setReply(null)} />}
      {closed && closed.closed.length > 1 && (
        <Alert tone="ok" className="items-center justify-between">
          <p>
            Closed: {closed.closed.map((c, n) => <span key={c.key}>{n > 0 && ", "}<IssueLink issueKey={c.key} /> ({c.status})</span>)}.
            {" "}Frankie closes their GitHub issues within a minute.
          </p>
          <Button variant="ghost" size="icon-sm" aria-label="Dismiss" onClick={() => setClosed(null)}><XIcon className="size-3.5" /></Button>
        </Alert>
      )}
      {issue.closed_at && (
        <Alert tone={issue.status === "canceled" ? "default" : "ok"}>
          <p className="[overflow-wrap:anywhere]">
            {issue.status === "canceled" ? "Canceled" : "Completed"} by {issue.closed_by || "someone"} on {formatWhen(issue.closed_at)}
            {issue.close_reason && <>: {issue.close_reason}</>}
          </p>
        </Alert>
      )}
    </div>
  );
}
