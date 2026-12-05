import { useQuery } from "@tanstack/react-query";
import { ArrowDownIcon, ArrowUpIcon, LinkIcon, UnlinkIcon } from "lucide-react";
import { useEffect, useState, type FormEvent } from "react";
import { useLinkProjectRepository, useOrderProjectRepositories, useSetFlagCleanupDays, useUnlinkProjectRepository } from "@/api/mutations";
import { meQuery, projectSettingsQuery, repositoriesQuery } from "@/api/queries";
import { can } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { ProjectMembers } from "@/components/app/project-members";
import { ProjectTrackerCard } from "@/components/app/project-tracker";
import { VerifyCredentialsCard } from "@/components/app/verify-credentials";
import { useProject } from "@/components/app/project";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Stepper } from "@/components/ui/stepper";
import { toast } from "@/components/ui/toast";
import { projectCrumb, projectTitle } from "@/crumbs";
import { ago, formatWhen } from "@/format";
import { changeText, cleanupSentence, MAX_CLEANUP_DAYS, parseCleanupDays } from "@/flags";
import { providerLabel } from "@/connections";
import { alsoIn, linkable, moved, type ProjectRepo } from "@/project-repos";

const selectClass =
  "flex h-9 w-full border border-edge bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// ProjectSettingsPage is what a project's people change about it in the UI: its
// repositories and their order, which an admin sets (M15, D172), and how many
// days a flag stays at everyone before its cleanup issue opens (D154). The rest
// of a project's settings live in .factory/config.yaml.
export function ProjectSettingsPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Project settings" }]);
  const me = useQuery(meQuery());
  const writable = can(me.data, project.key_prefix, "project.settings");
  // Linking and unlinking a repository stay with the deployment administrator (D187).
  const admin = me.data?.admin ?? false;
  const settings = useQuery(projectSettingsQuery(project.key_prefix));
  const save = useSetFlagCleanupDays();
  const [days, setDays] = useState("");
  const loaded = settings.data?.flagCleanupDays;
  useEffect(() => { if (loaded !== undefined) setDays(String(loaded)); }, [loaded]);

  const header = <PageHeader title="Project settings" sub={`what people change about ${projectTitle(project)} here; the rest is in .factory/config.yaml`} />;
  if (settings.isPending) return <div className="space-y-5">{header}<LoadingState rows={3} /></div>;
  if (settings.isError && !settings.data) {
    return <div className="space-y-5">{header}<ErrorState error={settings.error} what="the settings" onRetry={() => void settings.refetch()} /></div>;
  }
  const s = settings.data;
  const parsed = parseCleanupDays(days);
  const changed = "days" in parsed && parsed.days !== s.flagCleanupDays;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!("days" in parsed)) return;
    save.mutate({ project: project.key_prefix, days: parsed.days }, { onSuccess: () => toast("Flag cleanup saved.") });
  };

  return (
    <div className="space-y-5">
      {header}
      {settings.isError && <Alert tone="warn">Could not refresh the settings: {settings.error.message}. Showing what loaded last.</Alert>}
      <RepositoriesCard project={project.key_prefix} repositories={project.repositories ?? []} admin={admin} canOrder={writable} />

      <ProjectTrackerCard project={project.key_prefix} admin={admin} />

      {writable && <VerifyCredentialsCard project={project.key_prefix} />}

      <Card>
        <CardHeader>
          <div>
            <CardTitle>Feature flags</CardTitle>
            <CardDescription>
              {s.flagsEnabled
                ? "The project uses feature flags: a story or task needs a flag to start, unless it is labelled no-flag."
                : "The project does not use feature flags. Turn them on with flags: {enabled: true} in .factory/config.yaml."}
            </CardDescription>
          </div>
          <Badge tone={s.flagsEnabled ? "ok" : "neutral"}>{s.flagsEnabled ? "On" : "Off"}</Badge>
        </CardHeader>
        <CardContent>
          <form onSubmit={submit} className="grid max-w-md gap-3">
            <div className="grid gap-1">
              <label htmlFor="cleanup-days" className="text-[13px] font-medium">Days a flag stays at everyone before its cleanup issue opens</label>
              <Stepper id="cleanup-days" min={0} max={MAX_CLEANUP_DAYS} value={days} disabled={!writable || save.isPending} less="Fewer days" more="More days"
                aria-invalid={!("days" in parsed) || undefined} aria-describedby="cleanup-help" onChange={setDays} />
            </div>
            <p id="cleanup-help" className={"days" in parsed ? "text-xs text-muted-fg" : "text-xs text-bad"}>
              {"days" in parsed ? cleanupSentence(parsed.days) : parsed.error} The issue waits for someone to start it. From 0 to {MAX_CLEANUP_DAYS} days.
            </p>
            {!writable && <p className="text-xs text-muted-fg">Your role does not include editing the project settings.</p>}
            <WriteError error={save.error} what="save the setting" />
            {writable && (
              <div>
                <Button type="submit" disabled={save.isPending || !changed}>{save.isPending ? "Saving…" : "Save"}</Button>
              </div>
            )}
          </form>
        </CardContent>
      </Card>

      {can(me.data, project.key_prefix, "members.manage") && <ProjectMembers project={project.key_prefix} />}

      <Card>
        <CardHeader>
          <CardTitle>Changes made here</CardTitle>
        </CardHeader>
        <CardContent>
          {s.changes.length === 0 ? (
            <p className="text-[13px] text-muted-fg">Nobody has changed a setting here yet.</p>
          ) : (
            <ul className="space-y-2 text-[13px]">
              {s.changes.map((c) => (
                <li key={`${c.at}-${c.setting}`} className="flex flex-wrap items-baseline gap-x-2">
                  <span>{changeText(c)} by <span className="font-medium">{c.by}</span></span>
                  <time dateTime={c.at} title={formatWhen(c.at)} className="tnum text-xs text-muted-fg">{ago(c.at)}</time>
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

// RepositoriesCard lists the project's repositories in their order, which is the
// order their changes merge in. The primary one carries the project's issues and
// its .factory/ and stays linked; an admin links a registered repository no
// project has, unlinks the others and moves them up or down (D172).
function RepositoriesCard({ project, repositories, admin, canOrder }: { project: string; repositories: ProjectRepo[]; admin: boolean; canOrder: boolean }) {
  const all = useQuery({ ...repositoriesQuery(), enabled: admin });
  const link = useLinkProjectRepository();
  const unlink = useUnlinkProjectRepository();
  const order = useOrderProjectRepositories();
  const [choice, setChoice] = useState("");
  const free = linkable(all.data ?? [], project);
  const busy = link.isPending || unlink.isPending || order.isPending;
  const failure = link.error ?? unlink.error ?? order.error;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!choice) return;
    link.mutate({ project, repositoryID: choice }, { onSuccess: () => { setChoice(""); toast("Repository linked."); } });
  };

  return (
    <Card>
      <CardHeader>
        <div>
          <CardTitle>Repositories</CardTitle>
          <CardDescription>
            The project's changes merge in this order. Its issues come from the primary repository, which also holds its .factory/ configuration. A repository can belong to several projects: it is the primary of one, a member of the others, and has one merge queue.
          </CardDescription>
        </div>
        <Badge tone="neutral">{repositories.length}</Badge>
      </CardHeader>
      <CardContent className="space-y-3">
        <ol className="divide-y divide-line rounded-md border border-line" aria-label="Repositories in merge order">
          {repositories.map((r, i) => (
            <li key={r.id} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 py-2">
              <span className="tnum w-5 text-xs text-muted-fg" aria-label={`Position ${i + 1}`}>{i + 1}</span>
              <div className="min-w-0 flex-1 basis-48">
                <div className="mono break-all text-[13px] font-medium">{r.full_name}</div>
                <div className="text-xs text-muted-fg">
                  {r.provider ? `${providerLabel(r.provider)}, ` : ""}base branch <span className="mono">{r.base_branch}</span>
                </div>
                {alsoIn(r.also_in) && <div className="text-xs text-muted-fg" data-testid="repo-also-in">{alsoIn(r.also_in)}</div>}
              </div>
              {r.primary && <Badge tone="primary">Primary</Badge>}
              {(admin || canOrder) && (
                <div className="flex items-center gap-1">
                  <Button size="sm" variant="ghost" aria-label={`Move ${r.full_name} up`} disabled={busy || !canOrder || i === 0}
                    onClick={() => order.mutate({ project, ids: moved(repositories, i, -1) })}>
                    <ArrowUpIcon className="size-3.5" />
                  </Button>
                  <Button size="sm" variant="ghost" aria-label={`Move ${r.full_name} down`} disabled={busy || !canOrder || i === repositories.length - 1}
                    onClick={() => order.mutate({ project, ids: moved(repositories, i, 1) })}>
                    <ArrowDownIcon className="size-3.5" />
                  </Button>
                  {admin && !r.primary && (
                    <Button size="sm" variant="ghost" aria-label={`Unlink ${r.full_name}`} disabled={busy}
                      onClick={() => unlink.mutate({ project, repositoryID: r.id }, { onSuccess: () => toast(`Unlinked ${r.full_name}.`) })}>
                      <UnlinkIcon className="size-3.5" />Unlink
                    </Button>
                  )}
                </div>
              )}
            </li>
          ))}
          {repositories.length === 0 && <li className="px-3 py-2 text-[13px] text-muted-fg">No repository is linked.</li>}
        </ol>
        <WriteError error={failure} what="change the repositories" />
        {admin ? (
          <form onSubmit={submit} className="flex max-w-xl flex-wrap items-end gap-2">
            <label className="grid min-w-0 flex-1 basis-60 gap-1 text-[13px] font-medium">
              Link a registered repository
              <select className={selectClass} value={choice} disabled={busy || free.length === 0} onChange={(e) => setChoice(e.target.value)}>
                <option value="">{free.length === 0 ? "None left: add one under Git connections" : "Choose a repository…"}</option>
                {free.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.full_name} ({r.base_branch}){r.projects.length > 0 ? `, also in ${r.projects.map((p) => p.key_prefix.toUpperCase()).join(", ")}` : ""}
                  </option>
                ))}
              </select>
            </label>
            <Button type="submit" disabled={busy || !choice}><LinkIcon className="size-3.5" />Link</Button>
          </form>
        ) : (
          <p className="text-xs text-muted-fg">Only a deployment administrator links or unlinks repositories.</p>
        )}
      </CardContent>
    </Card>
  );
}
