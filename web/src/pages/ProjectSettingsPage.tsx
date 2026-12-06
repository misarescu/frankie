import { useQuery } from "@tanstack/react-query";
import { ArrowDownIcon, ArrowUpIcon } from "lucide-react";
import { useEffect, useState, type FormEvent } from "react";
import { useLinkProjectRepository, useOrderProjectRepositories, useSetFlagCleanupDays, useUnlinkProjectRepository } from "@/api/mutations";
import { meQuery, projectSettingsQuery, repositoriesQuery } from "@/api/queries";
import { can } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { ProjectMembers } from "@/components/app/project-members";
import { ProjectTrackerCard } from "@/components/app/project-tracker";
import { RoleSizesCard } from "@/components/app/role-sizes";
import { VerifyCredentialsCard } from "@/components/app/verify-credentials";
import { useProject } from "@/components/app/project";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Select } from "@/components/ui/select";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Note, PlateHead, RowList } from "@/components/app/plate";
import { Card, CardContent } from "@/components/ui/card";
import { Stepper } from "@/components/ui/stepper";
import { toast } from "@/components/ui/toast";
import { projectCrumb, projectTitle } from "@/crumbs";
import { ago, formatWhen } from "@/format";
import { changeText, cleanupSentence, MAX_CLEANUP_DAYS, parseCleanupDays } from "@/flags";
import { providerLabel } from "@/connections";
import { alsoIn, linkable, moved, type ProjectRepo } from "@/project-repos";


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
  if (settings.isPending) return <div className="space-y-3.5">{header}<LoadingState rows={3} /></div>;
  if (settings.isError && !settings.data) {
    return <div className="space-y-3.5">{header}<ErrorState error={settings.error} what="the settings" onRetry={() => void settings.refetch()} /></div>;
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
    <div className="space-y-3.5">
      {header}
      {settings.isError && <Alert tone="warn">Could not refresh the settings: {settings.error.message}. Showing what loaded last.</Alert>}
      <div className="grid items-start gap-3.5 lg:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
        <div className="grid content-start gap-2.5">
          <RepositoriesCard project={project.key_prefix} repositories={project.repositories ?? []} admin={admin} canOrder={writable} />

          <Card>
            <PlateHead title="Feature flags" />
            <CardContent>
              <form onSubmit={submit} className="grid gap-2.5">
                <div className="grid gap-1">
                  <label htmlFor="cleanup-days" className="field-label">Days a flag stays at everyone before its cleanup issue opens</label>
                  <Stepper id="cleanup-days" min={0} max={MAX_CLEANUP_DAYS} value={days} disabled={!writable || save.isPending} less="Fewer days" more="More days"
                    aria-invalid={!("days" in parsed) || undefined} aria-describedby="cleanup-help" onChange={setDays} />
                </div>
                <Note id="cleanup-help" className={"days" in parsed ? "mt-0" : "mt-0 text-bad"}>
                  {"days" in parsed ? cleanupSentence(parsed.days) : parsed.error} {s.flagsEnabled ? "The project uses feature flags." : "The project does not use feature flags yet: turn them on in .factory/config.yaml."}
                  {!writable && " Your role does not include editing the project settings."}
                </Note>
                <WriteError error={save.error} what="save the setting" />
                {writable && (
                  <div>
                    <Button type="submit" disabled={save.isPending || !changed}>{save.isPending ? "Saving…" : "Save"}</Button>
                  </div>
                )}
              </form>
            </CardContent>
          </Card>

          <RoleSizesCard project={project.key_prefix} writable={writable} />

          {writable && <VerifyCredentialsCard project={project.key_prefix} />}
        </div>

        <div className="grid content-start gap-2.5">
          {can(me.data, project.key_prefix, "members.manage") && <ProjectMembers project={project.key_prefix} />}

          <ProjectTrackerCard project={project.key_prefix} admin={admin} />

          <Card>
            <PlateHead title="Changes made here" />
            <CardContent>
              {s.changes.length === 0 ? (
                <p className="text-[13px] text-muted-fg">Nobody has changed a setting here yet.</p>
              ) : (
                <ul className="list-disc space-y-1 pl-[18px] text-[13.5px] [overflow-wrap:anywhere]">
                  {s.changes.map((c) => (
                    <li key={`${c.at}-${c.setting}`}>
                      {changeText(c)} by <b className="font-semibold">{c.by}</b>
                      {" · "}<time dateTime={c.at} title={formatWhen(c.at)}>{ago(c.at)}</time>
                    </li>
                  ))}
                </ul>
              )}
            </CardContent>
          </Card>
        </div>
      </div>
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
      <PlateHead title="Repositories in merge order" />
      <CardContent>
        <RowList aria-label="Repositories in merge order">
          {repositories.map((r, i) => (
            <li key={r.id}>
              <span className="tnum w-4 text-xs text-muted-fg" aria-label={`Position ${i + 1}`}>{i + 1}</span>
              <span className="mono text-[12.5px] [overflow-wrap:anywhere]">{r.full_name}</span>
              {r.primary && <Badge tone="primary">Primary</Badge>}
              <span className="text-xs text-muted-fg">
                {r.provider ? `${providerLabel(r.provider)}, ` : ""}base branch <span className="mono">{r.base_branch}</span>
                {alsoIn(r.also_in) && <span data-testid="repo-also-in">, {alsoIn(r.also_in)}</span>}
              </span>
              {(admin || canOrder) && (
                <div className="ml-auto flex items-center gap-1">
                  <Button size="icon-sm" variant="ghost" aria-label={`Move ${r.full_name} up`} disabled={busy || !canOrder || i === 0}
                    onClick={() => order.mutate({ project, ids: moved(repositories, i, -1) })}>
                    <ArrowUpIcon className="size-3.5" />
                  </Button>
                  <Button size="icon-sm" variant="ghost" aria-label={`Move ${r.full_name} down`} disabled={busy || !canOrder || i === repositories.length - 1}
                    onClick={() => order.mutate({ project, ids: moved(repositories, i, 1) })}>
                    <ArrowDownIcon className="size-3.5" />
                  </Button>
                  {admin && !r.primary && (
                    <Button size="sm" variant="destructive" aria-label={`Unlink ${r.full_name}`} disabled={busy}
                      onClick={() => unlink.mutate({ project, repositoryID: r.id }, { onSuccess: () => toast(`Unlinked ${r.full_name}.`) })}>
                      Unlink
                    </Button>
                  )}
                </div>
              )}
            </li>
          ))}
          {repositories.length === 0 && <li className="text-[13px] text-muted-fg">No repository is linked.</li>}
        </RowList>
        <WriteError error={failure} what="change the repositories" className="mb-2" />
        {admin && (
          <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
            <label className="field-label grid min-w-0 flex-1 basis-60 gap-1">
              Link a registered repository
              <Select value={choice} disabled={busy || free.length === 0} onChange={(e) => setChoice(e.target.value)}>
                <option value="">{free.length === 0 ? "None left: add one under Git connections" : "Choose a repository…"}</option>
                {free.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.full_name} ({r.base_branch}){r.projects.length > 0 ? `, also in ${r.projects.map((p) => p.key_prefix.toUpperCase()).join(", ")}` : ""}
                  </option>
                ))}
              </Select>
            </label>
            <Button type="submit" variant="outline" disabled={busy || !choice}>Link</Button>
          </form>
        )}
        <Note>
          {admin
            ? "Changes merge in this order. Issues and .factory/ come from the primary repository; a repository can belong to several projects."
            : "Only a deployment administrator links or unlinks repositories."}
        </Note>
      </CardContent>
    </Card>
  );
}
