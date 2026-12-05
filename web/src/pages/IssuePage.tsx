import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { AlertTriangleIcon, FileQuestionIcon } from "lucide-react";
import { ApiError, issueQuery, issuesQuery } from "@/api/queries";
import { useIssueCrumbs } from "@/components/app/Breadcrumbs";
import { IssueActivity } from "@/components/app/issue-activity";
import { IssueChildren } from "@/components/app/issue-children";
import { useRunProgress } from "@/components/app/issue-live-run";
import { IssueHeader } from "@/components/app/issue-header";
import { IssueOverview } from "@/components/app/issue-overview";
import { IssueRuns } from "@/components/app/issue-runs";
import { IssueWaiting } from "@/components/app/issue-waiting";
import { Stat, Stats } from "@/components/app/Stat";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { TabCount, Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { isFinished, leafStatuses, progress, subtree, type IssueDetail } from "@/issues";
import { latestRun } from "@/live";
import type { IssueTab } from "@/paths";
import { isActive, statusLabel } from "@/status";
import { usd } from "@/steps";

const route = getRouteApi("/issues/$key");

// Summary is the strip under the header (M9, the mock's .stats): what the issue
// cost (a parent its total, D142), how far it is (a leaf its run's steps, a
// parent its issues), its change requests, and what it waits for.
function Summary({ issue }: { issue: IssueDetail }) {
  const parent = issue.children.length > 0;
  const issues = useQuery({ ...issuesQuery(issue.project), enabled: parent }).data;
  const leaves = parent ? (issues ? leafStatuses(issues, issue.key) : issue.children.map((c) => c.status)) : [];
  const p = progress(leaves);
  const run = latestRun(issue);
  const steps = useRunProgress(run, run ? !isActive(run.status) : false).progress;
  const crs = issue.change_requests;
  const waits = issue.depends_on.filter((d) => !isFinished(d.status));
  const own = issue.usage.cost_usd;
  const tokens = `${(issue.usage.input_tokens + issue.usage.output_tokens).toLocaleString("en-US")} tokens`;
  return (
    <Stats>
      <Stat label="Total cost" value={usd(parent ? issue.total_cost_usd : own)} sub={parent ? `own ${usd(own)}` : tokens} />
      {parent
        ? <Stat label="Progress" tone="primary" value={`${p.merged} of ${p.total}`} sub={`issues merged${p.canceled ? `, ${p.canceled} canceled` : ""}`} />
        : <Stat label="Progress" tone="primary" value={run && steps.total > 0 ? `${steps.done} of ${steps.total}` : "-"}
            sub={run ? `steps of ${run.workflow}` : "not started"} />}
      <Stat label="Change requests" value={crs.length || "-"}
        sub={crs.length === 0 ? "none yet" : crs.length === 1 ? <><a href={crs[0]!.url} target="_blank" rel="noreferrer" className="link inline-block min-h-6 py-0.5">#{crs[0]!.number}</a>, {statusLabel(crs[0]!.status)}</>
          : `${crs.filter((c) => c.status === "merged").length} merged, ${crs.filter((c) => c.status === "open").length} open`} />
      <Stat label="Waits for" value={waits.length || "none"} tone={waits.length ? "warn" : undefined}
        sub={waits.length ? waits.map((d) => d.key).join(", ") : isFinished(issue.status) ? "finished" : issue.status === "draft" || issue.status === "ready" ? "can start now" : "nothing blocks it"} />
    </Stats>
  );
}

// IssuePage is one issue (M9): its header and actions, what waits for a
// person on it, a summary, and the Overview, Runs, Issues (a parent's) and
// Activity tabs, each a search param so back, forward and reload keep it.
export function IssuePage() {
  const { key } = route.useParams();
  const { tab } = route.useSearch();
  const navigate = route.useNavigate();
  const q = useQuery(issueQuery(key));
  useIssueCrumbs(key, { title: q.data?.title });

  if (q.isPending) return <LoadingState rows={6} />;
  if (q.isError && !q.data) {
    if (q.error instanceof ApiError && q.error.status === 404) {
      return (
        <EmptyState level={1} icon={<FileQuestionIcon className="size-6" />} title={`No issue ${key}`}>
          No project has an issue with this key. It may be mistyped, or from a project that is no longer configured.
        </EmptyState>
      );
    }
    return <ErrorState level={1} error={q.error} what={`issue ${key}`} onRetry={() => void q.refetch()} />;
  }
  const issue = q.data;
  const parent = issue.children.length > 0;
  const shown: IssueTab = tab === "issues" && !parent ? "overview" : (tab ?? "overview");
  const go = (t: string) => void navigate({ search: (s) => ({ ...s, tab: t === "overview" ? undefined : (t as IssueTab) }) });
  return (
    <div className="space-y-3.5">
      {q.isError && (
        <Alert tone="bad"><AlertTriangleIcon className="size-4" />Could not refresh {key}: {q.error.message}. Showing what was loaded last.</Alert>
      )}
      <IssueHeader issue={issue} />
      <IssueWaiting issue={issue} />
      <Summary issue={issue} />
      <Tabs value={shown} onValueChange={go}>
        <TabsList aria-label={`${key} sections`}>
          <TabsTrigger value="overview">Overview</TabsTrigger>
          <TabsTrigger value="runs">Runs<TabCount>{issue.runs.length}</TabCount></TabsTrigger>
          {parent && <TabsTrigger value="issues">Issues<IssueCount issue={issue} /></TabsTrigger>}
          <TabsTrigger value="activity">Activity</TabsTrigger>
        </TabsList>
        <TabsContent value="overview"><IssueOverview key={issue.key} issue={issue} /></TabsContent>
        <TabsContent value="runs"><IssueRuns issue={issue} /></TabsContent>
        {parent && <TabsContent value="issues"><IssueChildren issue={issue} /></TabsContent>}
        <TabsContent value="activity"><IssueActivity issue={issue} /></TabsContent>
      </Tabs>
    </div>
  );
}

// IssueCount is how many issues are under a parent, its whole subtree.
function IssueCount({ issue }: { issue: IssueDetail }) {
  const issues = useQuery(issuesQuery(issue.project)).data;
  return <TabCount>{issues ? subtree(issues, issue.key).rows.length : issue.children.length}</TabCount>;
}
