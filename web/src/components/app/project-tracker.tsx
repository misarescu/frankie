import { useQuery } from "@tanstack/react-query";
import { useEffect, useId, useState, type FormEvent } from "react";
import { useSetProjectTracker } from "@/api/mutations";
import { projectTrackerQuery, trackerScopesQuery, trackersQuery } from "@/api/queries";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import { providerLabel } from "@/connections";
import {
  filterHint, filterLabel, HOST_CHOICE, kindLabel, projectTrackerChanged, projectTrackerForm, projectTrackerProblem, projectTrackerRequest, scopeLabel,
  type ProjectTracker, type TrackerConnection,
} from "@/trackers";

const selectClass =
  "flex h-9 w-full border border-edge bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// ProjectTrackerCard is where a project's issues come from (M19, D213): its
// primary repository's git host, or a Jira or Linear connection with a scope
// and an optional filter. An administrator changes it, as with repositories
// (D187); everyone with access sees it.
export function ProjectTrackerCard({ project, admin }: { project: string; admin: boolean }) {
  const current = useQuery(projectTrackerQuery(project));
  const trackers = useQuery({ ...trackersQuery(), enabled: admin });
  if (current.isPending) return <LoadingState rows={2} />;
  if (current.isError && !current.data) return <ErrorState what="the project's tracker" error={current.error} onRetry={() => void current.refetch()} />;
  const t = current.data;
  return admin
    ? <TrackerForm project={project} saved={t} connections={trackers.data ?? []} loading={trackers.isPending} />
    : <TrackerSummary saved={t} />;
}

const hostText = (t: ProjectTracker) => `Primary repository's host${t.host_provider ? ` (${providerLabel(t.host_provider)})` : ""}`;

function TrackerSummary({ saved }: { saved: ProjectTracker }) {
  return (
    <Card role="region" aria-label="Issue tracker">
      <CardHeader>
        <div>
          <CardTitle>Issue tracker</CardTitle>
          <CardDescription>Where the project takes its issues from. Only a deployment administrator changes it.</CardDescription>
        </div>
        <Badge tone="neutral">{saved.kind ? kindLabel(saved.kind) : "Git host"}</Badge>
      </CardHeader>
      <CardContent className="text-[13px]">
        {saved.connection_id
          ? <p><span className="font-medium">{saved.connection_name}</span>, {scopeLabel(saved.kind)} <span className="mono">{saved.scope}</span>{saved.filter ? <>, filtered by <span className="mono [overflow-wrap:anywhere]">{saved.filter}</span></> : null}</p>
          : <p>{hostText(saved)}</p>}
      </CardContent>
    </Card>
  );
}

function TrackerForm({ project, saved, connections, loading }: { project: string; saved: ProjectTracker; connections: TrackerConnection[]; loading: boolean }) {
  const save = useSetProjectTracker();
  const id = useId();
  const [form, setForm] = useState(() => projectTrackerForm(saved));
  // A saved change re-reads the project's tracker: show what is stored.
  const stored = JSON.stringify(projectTrackerForm(saved));
  useEffect(() => { setForm(JSON.parse(stored)); }, [stored]);

  const chosen = connections.find((c) => c.id === form.connection);
  // Without a connector there is nothing to ask: the key is typed and not checked here.
  const listable = !!chosen?.connector;
  const scopes = useQuery({ ...trackerScopesQuery(form.connection), enabled: listable });
  const problem = projectTrackerProblem(saved, form);
  const changed = projectTrackerChanged(saved, form);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (problem || !changed) return;
    save.mutate({ project, ...projectTrackerRequest(form) }, { onSuccess: () => toast("Issue tracker saved.") });
  };

  const known = scopes.data?.some((s) => s.key === form.scope) ?? false;
  return (
    <Card role="region" aria-label="Issue tracker">
      <CardHeader>
        <div>
          <CardTitle>Issue tracker</CardTitle>
          <CardDescription>
            Where the project takes its issues from: its primary repository's git host, or a tracker connection and the Jira project or Linear team to read.
            A tracker's scope belongs to one project. Once the project has issues it can change its filter, not its tracker.
          </CardDescription>
        </div>
        <Badge tone="neutral">{saved.kind ? kindLabel(saved.kind) : "Git host"}</Badge>
      </CardHeader>
      <CardContent>
        <form onSubmit={submit} className="grid max-w-xl gap-3">
          <div className="grid gap-1">
            <label htmlFor={`${id}-tracker`} className="text-[13px] font-medium">Tracker</label>
            <select id={`${id}-tracker`} className={selectClass} value={form.connection} disabled={save.isPending || loading}
              onChange={(e) => setForm({ connection: e.target.value, scope: "", filter: "" })}>
              <option value={HOST_CHOICE}>{hostText(saved)}</option>
              {connections.map((c) => <option key={c.id} value={c.id}>{c.name} ({kindLabel(c.kind)})</option>)}
              {saved.connection_id && !chosen && !loading && !connections.some((c) => c.id === saved.connection_id) && (
                <option value={saved.connection_id}>{saved.connection_name}</option>
              )}
            </select>
          </div>

          {form.connection !== HOST_CHOICE && (
            <>
              <div className="grid gap-1">
                <label htmlFor={`${id}-scope`} className="text-[13px] font-medium">{scopeLabel(chosen?.kind ?? saved.kind)}</label>
                {scopes.isError || !listable ? (
                  <Input id={`${id}-scope`} value={form.scope} onChange={(e) => setForm({ ...form, scope: e.target.value })} disabled={save.isPending} placeholder="Key, such as FL" />
                ) : (
                  <select id={`${id}-scope`} className={selectClass} value={form.scope} disabled={save.isPending || scopes.isPending}
                    onChange={(e) => setForm({ ...form, scope: e.target.value })}>
                    <option value="">{scopes.isPending ? "Loading…" : "Choose…"}</option>
                    {!known && form.scope && <option value={form.scope}>{form.scope}</option>}
                    {scopes.data?.map((s) => <option key={s.key} value={s.key}>{s.key}, {s.name}</option>)}
                  </select>
                )}
              </div>
              {chosen && !chosen.connector && <p className="text-xs text-muted-fg">This control plane has no {kindLabel(chosen.kind)} connector yet, so the key is not checked against the tracker.</p>}
              {scopes.isError && <Alert tone="warn"><p className="text-xs">Could not list the scopes: {scopes.error.message}. Type the key; it is checked when saved.</p></Alert>}

              <div className="grid gap-1">
                <label htmlFor={`${id}-filter`} className="text-[13px] font-medium">{filterLabel(chosen?.kind ?? saved.kind)}</label>
                <Input id={`${id}-filter`} className="mono" value={form.filter} onChange={(e) => setForm({ ...form, filter: e.target.value })} disabled={save.isPending}
                  aria-describedby="tracker-filter-hint" placeholder="Optional" />
                <span id="tracker-filter-hint" className="text-xs text-muted-fg">{filterHint(chosen?.kind ?? saved.kind)}</span>
              </div>
            </>
          )}

          {problem && changed && <p role="alert" className="text-xs text-bad">{problem}</p>}
          <WriteError error={save.error} what="save the tracker" />
          <div>
            <Button type="submit" disabled={save.isPending || !changed || !!problem}>{save.isPending ? "Saving…" : "Save"}</Button>
          </div>
        </form>
      </CardContent>
    </Card>
  );
}
