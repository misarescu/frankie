import { useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { useDeleteProject, useRenameProject } from "@/api/mutations";
import { meQuery, projectDeletionQuery, projectsQuery } from "@/api/queries";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { AppLink } from "@/components/app/AppLink";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { useWindows } from "@/components/app/windows";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Note } from "@/components/app/plate";
import { Card, CardContent } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { toast } from "@/components/ui/toast";
import type { Project } from "@/issues";
import { paths } from "@/paths";
import { alsoIn } from "@/project-repos";
import { deleteSummary, issuesText, MAX_PROJECT_NAME, nameProblem } from "@/projects-admin";

// ProjectsPage lists every project with its repositories in merge order and its
// issues, and lets an administrator rename one or delete one whose work is done
// (D183). A project's key prefix never changes: issue keys use it.
export function ProjectsPage() {
  useCrumbs([{ label: "Settings" }, { label: "Projects" }]);
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const projects = useQuery({ ...projectsQuery(), enabled: admin });
  const windows = useWindows();

  if (me.isPending) return <LoadingState rows={4} />;
  if (!admin) {
    return (
      <div className="space-y-3.5">
        <PageHeader title="Projects" />
        <Alert tone="bad"><p>Administrator role is required to manage projects.</p></Alert>
      </div>
    );
  }

  const list = projects.data ?? [];
  const openRename = (p: Project) => windows.open(`rename ${p.key_prefix}`, (close) => <RenameProjectDialog project={p} close={close} />);
  const openDelete = (p: Project) => windows.open(`delete ${p.key_prefix}`, (close) => <DeleteProjectDialog project={p} close={close} />);


  return (
    <div className="space-y-3.5">
      <PageHeader title="Projects" sub="Every project with its repositories in merge order. Repositories are added under Git connections and linked in the project's settings." />

      <Card>
        <CardContent className="p-0">
          {projects.isPending ? (
            <LoadingState rows={3} />
          ) : projects.isError ? (
            <ErrorState what="projects" error={projects.error} onRetry={() => void projects.refetch()} />
          ) : list.length === 0 ? (
            <p className="p-3 text-sm text-muted-fg">No projects yet. Registering a repository under Git connections creates one.</p>
          ) : (
            <div>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="max-sm:hidden">Key</TableHead>
                    <TableHead>Name</TableHead>
                    <TableHead>Repositories</TableHead>
                    <TableHead>Issues</TableHead>
                    <TableHead className="text-right">Actions</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {list.map((p) => (
                    <TableRow key={p.id}>
                      <TableCell className="mono text-[12.5px] max-sm:hidden">{p.key_prefix}</TableCell>
                      <TableCell className="min-w-28 break-words">{p.name}<span className="mono block text-xs text-muted-fg sm:hidden">{p.key_prefix}</span></TableCell>
                      <TableCell className="min-w-40">
                        {p.repositories.length === 0 ? (
                          <span className="text-xs text-muted-fg">No repository</span>
                        ) : (
                          <ol className="space-y-0.5" aria-label={`Repositories of ${p.name}`}>
                            {p.repositories.map((r) => (
                              <li key={r.id} className="flex flex-wrap items-center gap-1.5">
                                <span className="mono break-all text-[12.5px]">{r.full_name}</span>
                                {r.primary && <Badge tone="primary">Primary</Badge>}
                                {alsoIn(r.also_in) && <span className="text-xs text-muted-fg" data-testid="repo-also-in">{alsoIn(r.also_in)}</span>}
                              </li>
                            ))}
                          </ol>
                        )}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-xs">{issuesText(p)}</TableCell>
                      <TableCell className="text-right">
                        <div className="flex justify-end gap-1.5">
                          <Button size="sm" variant="outline" asChild>
                            <AppLink href={paths.projectSettings(p.key_prefix)} aria-label={`Settings of ${p.name}`}>Settings</AppLink>
                          </Button>
                          <Button size="sm" variant="outline" aria-label={`Rename ${p.name}`} onClick={() => openRename(p)}>Rename</Button>
                          <Button size="sm" variant="destructive" aria-label={`Delete ${p.name}`} onClick={() => openDelete(p)}>Delete</Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </CardContent>
      </Card>
      <Note>A key prefix never changes. A project is deleted only once none of its work is in progress; its repositories stay registered.</Note>
    </div>
  );
}

// RenameProjectDialog renames a project; its key prefix stays (a window, D229).
function RenameProjectDialog({ project: renaming, close }: { project: Project; close: () => void }) {
  const projects = useQuery(projectsQuery());
  const rename = useRenameProject();
  const [name, setName] = useState(renaming.name);
  const problem = nameProblem(name, renaming.name, projects.data ?? []);
  const submitRename = (e: FormEvent) => {
    e.preventDefault();
    if (problem) return;
    rename.mutate({ project: renaming.key_prefix, name }, {
      onSuccess: () => { toast(`Renamed ${renaming.key_prefix} to ${name.trim()}.`); close(); },
    });
  };
  return (
    <Dialog open onOpenChange={(open) => { if (!open && !rename.isPending) close(); }}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Rename {renaming.key_prefix}</DialogTitle>
          <DialogDescription>The key prefix <span className="mono">{renaming.key_prefix}</span> stays: issue keys and branches use it.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submitRename} className="space-y-3">
          <label className="grid gap-1 field-label">
            Name
            <Input value={name} maxLength={MAX_PROJECT_NAME * 4} autoFocus onChange={(e) => setName(e.target.value)} aria-invalid={problem !== ""} />
          </label>
          {problem && name !== renaming.name && <p role="alert" className="text-xs text-bad">{problem}</p>}
          <WriteError error={rename.error} what="rename the project" />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={rename.isPending || problem !== "" || name.trim() === renaming.name}>Save</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// DeleteProjectDialog says what deleting a project removes, or what keeps it
// from being deleted, before it does (a window).
function DeleteProjectDialog({ project: deleting, close }: { project: Project; close: () => void }) {
  const remove = useDeleteProject();
  const deletion = useQuery(projectDeletionQuery(deleting.key_prefix));
  const blockers = deletion.data?.blockers ?? [];
  const confirmDelete = () => {
    remove.mutate(deleting.key_prefix, {
      onSuccess: () => { toast(`Deleted project ${deleting.name}.`); close(); },
    });
  };
  return (
    <Dialog open onOpenChange={(open) => { if (!open && !remove.isPending) close(); }}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Delete {deleting.name}?</DialogTitle>
          <DialogDescription>This cannot be undone.</DialogDescription>
        </DialogHeader>
        {deletion.isPending ? (
          <LoadingState rows={1} />
        ) : deletion.isError ? (
          <ErrorState what="what the delete would do" error={deletion.error} onRetry={() => void deletion.refetch()} />
        ) : blockers.length > 0 ? (
          <Alert tone="bad">
            <div>
              <p>{deleting.name} cannot be deleted while it has</p>
              <ul className="mt-1 list-disc pl-5">{blockers.map((b) => <li key={b}>{b}</li>)}</ul>
              <p className="mt-1">Let that work finish, or cancel it, and try again.</p>
            </div>
          </Alert>
        ) : (
          <p className="text-sm">{deletion.data ? deleteSummary(deleting, deletion.data) : ""}</p>
        )}
        <WriteError error={remove.error} what="delete the project" />
        <DialogFooter>
          <Button type="button" variant="outline" onClick={close}>Cancel</Button>
          <Button variant="destructive" disabled={remove.isPending || !deletion.data || blockers.length > 0} onClick={confirmDelete}>
            Delete project
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
