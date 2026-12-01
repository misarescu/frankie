import { useQuery } from "@tanstack/react-query";
import { useEffect, useState, type FormEvent } from "react";
import { useSetFlagCleanupDays } from "@/api/mutations";
import { meQuery, projectSettingsQuery } from "@/api/queries";
import { canOperate, effectiveRole } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { ProjectMembers } from "@/components/app/project-members";
import { useProject } from "@/components/app/project";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import { projectCrumb, projectTitle } from "@/crumbs";
import { ago, formatWhen } from "@/format";
import { changeText, cleanupSentence, MAX_CLEANUP_DAYS, parseCleanupDays } from "@/flags";

// ProjectSettingsPage is what a member changes about a project in the UI: for
// now, how many days a flag stays at everyone before its cleanup issue opens
// (D154). The rest of a project's settings live in .factory/config.yaml.
export function ProjectSettingsPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Project settings" }]);
  const me = useQuery(meQuery());
  const writable = canOperate(effectiveRole(me.data, project.key_prefix));
  const settings = useQuery(projectSettingsQuery(project.key_prefix));
  const save = useSetFlagCleanupDays();
  const [days, setDays] = useState("");
  const loaded = settings.data?.flagCleanupDays;
  useEffect(() => { if (loaded !== undefined) setDays(String(loaded)); }, [loaded]);

  const header = <PageHeader title="Project settings" sub={`what a member changes about ${projectTitle(project)} here; the rest is in .factory/config.yaml`} />;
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
            <label className="grid gap-1 text-[13px] font-medium">
              Days a flag stays at everyone before its cleanup issue opens
              <Input inputMode="numeric" className="tnum w-28" value={days} disabled={!writable || save.isPending}
                aria-invalid={!("days" in parsed) || undefined} aria-describedby="cleanup-help"
                onChange={(e) => setDays(e.target.value)} />
            </label>
            <p id="cleanup-help" className={"days" in parsed ? "text-xs text-muted-fg" : "text-xs text-bad"}>
              {"days" in parsed ? cleanupSentence(parsed.days) : parsed.error} The issue waits for someone to start it. From 0 to {MAX_CLEANUP_DAYS} days.
            </p>
            {!writable && <p className="text-xs text-muted-fg">Only a member can change this.</p>}
            <WriteError error={save.error} what="save the setting" />
            {writable && (
              <div>
                <Button type="submit" disabled={save.isPending || !changed}>{save.isPending ? "Saving…" : "Save"}</Button>
              </div>
            )}
          </form>
        </CardContent>
      </Card>

      <ProjectMembers project={project.key_prefix} />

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
