import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { AlertTriangleIcon, CheckCheckIcon, CheckIcon, InboxIcon } from "lucide-react";
import { useState } from "react";
import { approvalsQuery, issuesQuery, meQuery, plansQuery, questionsQuery, releasesQuery, runsQuery, specsQuery, triageQuery } from "@/api/queries";
import { useRetryIssue, useStartIssues, useStopIssues } from "@/api/mutations";
import { can } from "@/auth";
import { BoardGraph } from "@/components/app/board-graph";
import { BoardLanes } from "@/components/app/board-lanes";
import { useConfirm } from "@/components/app/ConfirmDestructive";
import { NewIssueDialog } from "@/components/app/new-issue-dialog";
import { PlanIdeaDialog } from "@/components/app/plan-idea-dialog";
import { useWindows } from "@/components/app/windows";
import { StartReplyPanel } from "@/components/app/StartReplyPanel";
import { BoardTree } from "@/components/app/board-tree";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { Stat, Stats } from "@/components/app/Stat";
import { EmptyState, ErrorState, InboxAlert, LoadingState } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Segmented } from "@/components/ui/segmented";
import { Skeleton } from "@/components/ui/skeleton";
import { drafts } from "@/backlog";
import { boardRows, boardSummary, graphIssues, listSelectable, type Inbox } from "@/board";
import { projectCrumb } from "@/crumbs";
import { canWriteIssues, relationsSupported } from "@/issue-write";
import { canStop, type Project, type StartReply } from "@/issues";
import { paths } from "@/paths";
import { usd } from "@/steps";

const route = getRouteApi("/projects/$project/board");

// BoardPage is a project's issues (M5, M9, D225): a summary, the leaves in
// lanes, the hierarchy as a tree or the dependency graph, and starting or
// stopping what is selected. A new project starts with nothing selected.
export function BoardPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Board" }]);
  return <Board key={project.name} project={project} />;
}

function Board({ project }: { project: Project }) {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const view = search.view ?? "lanes";
  const finished = search.finished === 1;
  const issues = useQuery(issuesQuery(project.name));
  const approvals = useQuery(approvalsQuery());
  const questions = useQuery(questionsQuery());
  const specs = useQuery(specsQuery());
  const plans = useQuery(plansQuery());
  const triage = useQuery(triageQuery());
  const runs = useQuery(runsQuery());
  const releases = useQuery(releasesQuery(project.name));
  const me = useQuery(meQuery());
  const writable = can(me.data, project.key_prefix, "issues.write");
  const runnable = can(me.data, project.key_prefix, "issues.run");
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [reply, setReply] = useState<StartReply | null>(null);
  const windows = useWindows();
  const start = useStartIssues();
  const stop = useStopIssues();
  const retry = useRetryIssue();
  const confirm = useConfirm();
  const [stopped, setStopped] = useState<string[] | null>(null);

  const inbox: Inbox | undefined = approvals.data && questions.data && specs.data
    ? { approvals: approvals.data, questions: questions.data, specs: specs.data, plans: plans.data, triage: triage.data }
    : undefined;
  const flip = (set: ReadonlySet<string>, key: string, on: boolean) => {
    const next = new Set(set);
    if (on) next.add(key);
    else next.delete(key);
    return next;
  };
  const unselect = (keys: string[]) => setSelected((s) => new Set([...s].filter((k) => !keys.includes(k))));
  const startKeys = (keys: string[], done?: () => void) => {
    setReply(null);
    setStopped(null);
    stop.reset();
    start.mutate(keys, {
      onSuccess: (r) => { setReply(r); unselect(keys); done?.(); },
    });
  };
  // A failed issue runs again through a retry; the others are started.
  const runKeys = (keys: string[], done?: () => void) => {
    const failed = keys.filter((k) => issues.data?.find((i) => i.key === k)?.status === "failed");
    const rest = keys.filter((k) => !failed.includes(k));
    if (failed.length === 0) return startKeys(keys, done);
    setReply(null);
    setStopped(null);
    retry.reset();
    void Promise.all(failed.map((k) => retry.mutateAsync(k))).then(() => {
      unselect(failed);
      if (rest.length > 0) startKeys(rest, done);
      else done?.();
    }, () => undefined);
  };
  const stopKeys = (keys: string[], done?: () => void) => {
    setReply(null);
    start.reset();
    stop.mutate(keys, {
      onSuccess: (r) => { setStopped(r.stopped); unselect(keys); done?.(); },
    });
  };
  const setFinished = (on: boolean) => void navigate({ search: (s) => ({ ...s, finished: on ? 1 : undefined }) });

  const backlog = issues.data ? drafts(issues.data).length : 0;
  const header = (
    <PageHeader
      title="Board"
      sub={<span className="[overflow-wrap:anywhere]">{project.name} · its issues as they nest, with what each waits for</span>}
      actions={
        <>
          {backlog > 0 && (
            <AppLink href={paths.backlog(project.key_prefix)} className="px-1 text-[13px] link">
              {backlog} {backlog === 1 ? "draft" : "drafts"} in backlog →
            </AppLink>
          )}
          {writable && canWriteIssues(project) && (
            <>
              <Button variant="outline" onClick={() => windows.open("new-issue", (close) => <NewIssueDialog project={project} close={close} />)}>New issue</Button>
            </>
          )}
          {writable && canWriteIssues(project) && relationsSupported(project) && (
            <>
              <Button variant="outline" onClick={() => windows.open("plan", (close) => <PlanIdeaDialog project={project} close={close} />)}>Plan from idea</Button>
            </>
          )}
        </>
      }
    />
  );

  if (issues.isPending) return <div className="space-y-3.5">{header}<LoadingState rows={6} /></div>;
  if (!issues.data) {
    return <div className="space-y-3.5">{header}<ErrorState error={issues.error} what="the issues" onRetry={() => void issues.refetch()} /></div>;
  }

  const all = issues.data;
  const rows = boardRows(all, { finished, collapsed });
  const summary = boardSummary(project, all, inbox, runs.data && releases.data ? { runs: runs.data, releases: releases.data } : undefined);
  const hiddenFinished = !finished && rows.length === 0 && all.length > 0;
  const counting = [approvals, questions, specs, plans, triage, runs, releases].some((q) => q.isPending);
  const status = new Map(all.map((i) => [i.key, i.status]));
  const byKey = new Map(all.map((i) => [i.key, i]));
  const parents = new Set(all.flatMap((i) => (i.parent ? [i.parent] : [])));
  const toStop = [...selected].filter((k) => canStop(status.get(k) ?? ""));
  const toStart = [...selected].filter((k) => byKey.has(k) && !canStop(status.get(k) ?? "") && listSelectable(byKey.get(k)!, parents));
  const askStop = (keys: string[], done?: () => void) => { if (keys.length) confirm(confirmStop(keys), () => stopKeys(keys, done)); };

  return (
    <div className="space-y-3.5">
      {header}
      {start.error && (
        <Alert tone="bad">
          <AlertTriangleIcon className="size-4" />
          <div className="min-w-0 [overflow-wrap:anywhere]">Could not start the issues: {start.error.message}</div>
        </Alert>
      )}
      {retry.error && (
        <Alert tone="bad">
          <AlertTriangleIcon className="size-4" />
          <div className="min-w-0 [overflow-wrap:anywhere]">Could not retry the issues: {retry.error.message}</div>
        </Alert>
      )}
      {stop.error && (
        <Alert tone="bad">
          <AlertTriangleIcon className="size-4" />
          <div className="min-w-0 [overflow-wrap:anywhere]">Could not stop the issues: {stop.error.message}</div>
        </Alert>
      )}
      {stopped && (
        <Alert tone="ok">
          <CheckIcon className="size-4" />
          <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">Stopped {stopped.join(", ")}: {stopped.length === 1 ? "its run ends and it goes" : "their runs end and they go"} back to ready until someone starts {stopped.length === 1 ? "it" : "them"} again.</div>
          <Button variant="ghost" size="sm" onClick={() => setStopped(null)}>Dismiss</Button>
        </Alert>
      )}
      {reply && <StartReplyPanel reply={reply} onDismiss={() => setReply(null)} />}
      {issues.isError && (
        <Alert tone="warn">
          <AlertTriangleIcon className="size-4" />
          <div className="min-w-0 [overflow-wrap:anywhere]">Could not refresh the issues ({issues.error.message}); showing what was loaded last.</div>
        </Alert>
      )}
      <InboxAlert reads={[approvals, questions, specs, plans, triage]} />
      <Stats>
        <Stat label="Running" value={summary.running} sub="issues with a run going" tone={summary.running ? "primary" : undefined} />
        <AppLink href={paths.approvals()} className="hover:bg-primary-soft">
          <Stat label="Waiting for you" value={summary.waiting ?? (counting ? <Skeleton className="mt-1 h-5 w-6" /> : "-")} sub="gates, questions, specs, plans, triage" tone={summary.waiting ? "warn" : undefined} />
        </AppLink>
        <Stat label="Merged" value={summary.merged} sub="merged, released or done" />
        <Stat label="Spent" value={usd(summary.spent)} sub="all issues, rolled up" />
      </Stats>
      <Segmented
        label="View"
        value={view}
        onValueChange={(v) => void navigate({ search: (s) => ({ ...s, view: v === "lanes" ? undefined : v }) })}
        options={[
          { value: "lanes", label: "Lanes" },
          { value: "list", label: "List" },
          { value: "graph", label: "Dependencies" },
        ]}
      />
      {all.length === 0 ? (
        <EmptyState icon={<InboxIcon className="size-6" />} title="No issues yet">
          Issues appear here once they sync from {project.name}: give a GitHub issue the project's factory label and Frankie picks it up, with its sub-issues and blockers.
        </EmptyState>
      ) : view === "graph" ? (
        <BoardGraph issues={graphIssues(all, finished)} />
      ) : view === "lanes" ? (
        <BoardLanes project={project.key_prefix} issues={all} releases={releases.data} runnable={runnable} pending={start.isPending || stop.isPending || retry.isPending} onRun={runKeys} onStop={askStop} />
      ) : (
        <Card className="overflow-hidden">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-line px-3 py-2">
            <div className="flex flex-wrap items-center gap-x-2 text-xs text-muted-fg">
              <span><b className="font-semibold text-fg">{rows.length}</b> {rows.length === 1 ? "issue" : "issues"}</span>
              <span aria-hidden="true" className="max-sm:hidden">·</span>
              <span>epics and stories show the cost of everything under them</span>
            </div>
            <label htmlFor="show-finished" className="flex cursor-pointer items-center gap-2 text-xs text-muted-fg">
              <Checkbox id="show-finished" checked={finished} onCheckedChange={(v) => setFinished(v === true)} />
              Show finished
            </label>
            {runnable && (
              <div className="ml-auto flex flex-wrap gap-2">
                <Button size="sm" variant="destructive" disabled={toStop.length === 0 || stop.isPending} onClick={() => askStop(toStop)}>
                  Stop selected ({toStop.length})
                </Button>
                <Button size="sm" disabled={toStart.length === 0 || start.isPending || retry.isPending} onClick={() => runKeys(toStart)}>
                  Start selected ({toStart.length})
                </Button>
              </div>
            )}
          </div>
          {hiddenFinished ? (
            <EmptyState
              className="rounded-none border-0"
              icon={<CheckCheckIcon className="size-6" />}
              title="Everything here is finished"
              action={<Button variant="outline" size="sm" onClick={() => setFinished(true)}>Show finished</Button>}
            >
              Every issue of {project.name} is merged, released, done or canceled.
            </EmptyState>
          ) : (
            <BoardTree
              rows={rows}
              issues={all}
              inbox={inbox}
              selected={selected}
              onSelect={(k, on) => setSelected((s) => flip(s, k, on))}
              collapsed={collapsed}
              onCollapse={(k) => setCollapsed((s) => flip(s, k, !s.has(k)))}
            />
          )}
        </Card>
      )}
    </div>
  );
}

// confirmStop says what stopping issues does (D226) before it is done.
function confirmStop(keys: string[]) {
  const one = keys.length === 1;
  return {
    title: one ? `Stop ${keys[0]}?` : `Stop ${keys.length} issues?`,
    lines: [
      `${keys.join(", ")}: ${one ? "its run is" : "their runs are"} canceled, and what the agent pushed stays on ${one ? "its branch" : "their branches"}.`,
      `${one ? "It goes" : "They go"} back to ready and wait${one ? "s" : ""} until someone starts ${one ? "it" : "them"} again.`,
    ],
    blocked: false,
    typeToConfirm: null,
    confirmLabel: one ? "Stop" : `Stop ${keys.length}`,
  };
}
