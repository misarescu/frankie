import { useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { useCreateRole, useDeleteRole, useSaveRole } from "@/api/mutations";
import { meQuery, rolesQuery } from "@/api/queries";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { useWindows } from "@/components/app/windows";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import {
  deleteBlocker, membersText, permissionLabels, roleBody, roleNameProblem, togglePermission, VIEW_PERMISSION,
  type ProjectRole, type RoleForm,
} from "@/roles";

// What the dialog edits: null is closed, "new" a role being made, else the one edited.
type Editing = { kind: "new" } | { kind: "edit"; role: ProjectRole };

// RolesPage is where an administrator defines roles (D188): a named set of
// permissions from a fixed catalogue. A role is held per project, so a change
// to its permissions applies at once to everyone who holds it, in every project.
export function RolesPage() {
  useCrumbs([{ label: "Settings" }, { label: "Roles" }]);
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const roles = useQuery({ ...rolesQuery(), enabled: admin });
  const windows = useWindows();
  const openRole = (editing: Editing) => windows.open(editing.kind === "edit" ? `role ${editing.role.name}` : "new role", (close) => <RoleDialog editing={editing} close={close} />);
  const remove = useDeleteRole();

  if (me.isPending) return <LoadingState rows={4} />;
  if (!admin) {
    return (
      <div className="space-y-4">
        <PageHeader title="Roles" />
        <Alert tone="bad"><p>Administrator role is required to define roles.</p></Alert>
      </div>
    );
  }
  const catalogue = roles.data?.permissions ?? [];
  return (
    <div className="space-y-3.5">
      <PageHeader
        title="Roles"
        sub="What a member may do in a project. A person holds one role in each project they belong to."
        actions={<Button onClick={() => openRole({ kind: "new" })}>New role</Button>}
      />
      <WriteError error={remove.error} what="delete the role" />
      {roles.isPending ? <LoadingState rows={4} />
        : roles.isError ? <ErrorState error={roles.error} what="the roles" onRetry={() => void roles.refetch()} />
        : (
          <Card>
            <CardContent className="p-0">
              <Table aria-label="Roles">
                <TableHeader>
                  <TableRow>
                    <TableHead>Name</TableHead>
                    <TableHead>Description</TableHead>
                    <TableHead>Permissions</TableHead>
                    <TableHead className="text-right">Actions</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {roles.data.roles.map((r) => {
                    const blocked = deleteBlocker(r);
                    return (
                      <TableRow key={r.name}>
                        <TableCell>
                          <div className="flex flex-wrap items-center gap-2">
                            <b className="mono font-semibold">{r.name}</b>
                            {r.preset && <Badge tone="outline">Preset</Badge>}
                          </div>
                          <div className="mt-0.5 text-xs text-muted-fg">{membersText(r.members)}</div>
                        </TableCell>
                        <TableCell className="min-w-40 text-muted-fg">{r.description}</TableCell>
                        <TableCell className="min-w-48">
                          {permissionLabels(r.permissions, catalogue).join(" · ")}
                          {blocked && <div className="mt-1 text-xs text-muted-fg">{blocked}</div>}
                        </TableCell>
                        <TableCell className="text-right">
                          <div className="flex justify-end gap-2">
                            <Button size="sm" variant="outline" aria-label={`Edit ${r.name}`} onClick={() => openRole({ kind: "edit", role: r })}>Edit</Button>
                            <Button size="sm" variant="destructive" aria-label={`Delete ${r.name}`} disabled={blocked !== "" || remove.isPending} title={blocked || undefined}
                              onClick={() => remove.mutate(r.name, { onSuccess: () => toast(`Deleted the role ${r.name}.`) })}>
                              Delete
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
        )}
    </div>
  );
}

// RoleDialog creates a role or edits one (a window, D229). Each open starts
// from the role as it is then.
function RoleDialog({ editing, close }: { editing: Editing; close: () => void }) {
  const roles = useQuery(rolesQuery());
  return (
    <Dialog open onOpenChange={(o) => { if (!o) close(); }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        {roles.data
          ? <RoleForm editing={editing} roles={roles.data.roles} catalogue={roles.data.permissions ?? []} onClose={close} />
          : <><DialogHeader><DialogTitle>{editing.kind === "edit" ? `Edit ${editing.role.name}` : "New role"}</DialogTitle></DialogHeader><LoadingState rows={3} /></>}
      </DialogContent>
    </Dialog>
  );
}

function RoleForm({ editing, roles, catalogue, onClose }: {
  editing: Editing;
  roles: ProjectRole[];
  catalogue: { key: string; label: string; description: string }[];
  onClose: () => void;
}) {
  const role = editing.kind === "edit" ? editing.role : undefined;
  const create = useCreateRole();
  const save = useSaveRole();
  const [form, setForm] = useState<RoleForm>({
    name: role?.name ?? "",
    description: role?.description ?? "",
    permissions: role?.permissions ?? [VIEW_PERMISSION],
  });
  const pending = create.isPending || save.isPending;
  const taken = roles.filter((r) => r.name !== role?.name).map((r) => r.name);
  const problem = role?.preset ? "" : roleNameProblem(form.name, taken);
  const body = roleBody({ ...form, name: role?.preset ? role.name : form.name }, catalogue);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (problem) return;
    if (role) save.mutate({ name: role.name, body }, { onSuccess: () => { toast(`Saved the role ${body.name}.`); onClose(); } });
    else create.mutate(body, { onSuccess: () => { toast(`Created the role ${body.name}.`); onClose(); } });
  };

  return (
    <form onSubmit={submit} className="grid gap-3">
      <DialogHeader>
        <DialogTitle>{role ? `Edit ${role.name}` : "New role"}</DialogTitle>
        <DialogDescription>
          {role ? `A change applies at once to the ${membersText(role.members)} holding it.` : "Choose what a person with this role may do in a project."}
        </DialogDescription>
      </DialogHeader>
      <label className="grid gap-1 field-label">
        Name
        <Input autoFocus={!role} value={form.name} disabled={pending || role?.preset} maxLength={32} placeholder="e.g. releaser-less"
          onChange={(e) => setForm({ ...form, name: e.target.value })} aria-invalid={form.name !== "" && problem !== ""} />
        {role?.preset ? <span className="font-sans text-xs font-normal tracking-normal text-muted-fg normal-case">A preset role keeps its name.</span>
          : form.name !== "" && problem !== "" && <span className="font-sans text-xs font-normal tracking-normal text-bad normal-case">{problem}</span>}
      </label>
      <label className="grid gap-1 field-label">
        Description
        <Input value={form.description} disabled={pending} maxLength={200} onChange={(e) => setForm({ ...form, description: e.target.value })} />
      </label>
      <fieldset className="grid gap-1.5">
        <legend className="mb-1 text-[13px] font-medium">Permissions</legend>
        {catalogue.map((p) => {
          const locked = p.key === VIEW_PERMISSION;
          return (
            <label key={p.key} className="flex items-start gap-2.5 rounded-md border border-line px-3 py-2 text-[13px]">
              <input type="checkbox" className="mt-0.5 accent-[var(--primary)]" checked={locked || form.permissions.includes(p.key)} disabled={pending || locked}
                onChange={(e) => setForm({ ...form, permissions: togglePermission(form.permissions, p.key, e.target.checked, catalogue) })} />
              <span>
                <span className="block font-medium">{p.label}{locked && <span className="ml-1.5 text-xs font-normal text-muted-fg">(every role has it)</span>}</span>
                {p.description && <span className="block text-xs text-muted-fg">{p.description}</span>}
              </span>
            </label>
          );
        })}
      </fieldset>
      <WriteError error={create.error ?? save.error} what="save the role" />
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>Cancel</Button>
        <Button type="submit" disabled={pending || problem !== ""}>{role ? "Save role" : "Create role"}</Button>
      </DialogFooter>
    </form>
  );
}
