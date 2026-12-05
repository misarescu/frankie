import { useQuery } from "@tanstack/react-query";
import { PlugIcon } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { useCreateDriverCredential, useDeleteDriverCredential, useUpdateDriverCredential } from "@/api/mutations";
import { driverCredentialsQuery, meQuery } from "@/api/queries";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { useWindows } from "@/components/app/windows";
import { Alert } from "@/components/ui/alert";
import { Select } from "@/components/ui/select";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Note } from "@/components/app/plate";
import { Card, CardContent } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import {
  blankForm, driverCredentialKinds, endpointPlaceholder, formOf, kindHelp, kindLabel, requestOf,
  type DriverCredential, type DriverCredentialForm, type DriverCredentialKind,
} from "@/driver-credentials";
import { ago } from "@/format";


export function DriverCredentialsPage() {
  useCrumbs([{ label: "Settings" }, { label: "Driver credentials" }]);
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const credentials = useQuery(driverCredentialsQuery());
  const windows = useWindows();


  if (me.isPending) return <LoadingState rows={4} />;


  const openNew = () => windows.open("credential", (close) => <CredentialDialog editing={null} close={close} />);
  const openEdit = (c: DriverCredential) => windows.open(`credential ${c.id}`, (close) => <CredentialDialog editing={c} close={close} />);
  const list = credentials.data ?? [];

  return (
    <div className="space-y-3.5">
      <PageHeader
        title="Driver credentials"
        sub="Argo CD tokens and registry logins that release stages use through the argocd or registry driver."
        actions={admin ? <Button onClick={openNew}>Add credential</Button> : undefined}
      />

      {!admin && <Alert tone="default"><p className="text-xs">Only an administrator can add, change or remove driver credentials.</p></Alert>}

      {credentials.isPending ? (
        <LoadingState rows={3} />
      ) : credentials.isError ? (
        <ErrorState what="driver credentials" error={credentials.error} onRetry={() => void credentials.refetch()} />
      ) : list.length === 0 ? (
        <EmptyState icon={<PlugIcon className="size-6" />} title="No driver credentials yet"
          action={admin ? <Button onClick={openNew}>Add credential</Button> : undefined}>
          Add an Argo CD token or a registry login so a stage can use the argocd or registry driver.
        </EmptyState>
      ) : (
        <>
          <Card>
            <CardContent className="p-0">
              <Table aria-label="Driver credentials">
                <TableHeader>
                  <TableRow>
                    <TableHead>Name</TableHead>
                    <TableHead>Kind</TableHead>
                    <TableHead>Endpoint</TableHead>
                    <TableHead>User</TableHead>
                    <TableHead>Secret</TableHead>
                    <TableHead>Changed</TableHead>
                    {admin && <TableHead className="text-right">Actions</TableHead>}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {list.map((c) => (
                    <TableRow key={c.id}>
                      <TableCell className="mono text-[12.5px] [overflow-wrap:anywhere]">{c.name}</TableCell>
                      <TableCell>{kindLabel(c.kind)}</TableCell>
                      <TableCell className="mono text-xs text-muted-fg [overflow-wrap:anywhere]">{c.endpoint}</TableCell>
                      <TableCell>{c.username ? <span className="mono text-xs [overflow-wrap:anywhere]">{c.username}</span> : <span className="text-muted-fg">—</span>}</TableCell>
                      <TableCell><Badge tone="ok"><span className="mono">{c.secret_hint}</span></Badge></TableCell>
                      <TableCell className="text-xs whitespace-nowrap text-muted-fg">{c.updated_by ? `${c.updated_by}, ` : ""}{ago(c.updated_at)}</TableCell>
                      {admin && (
                        <TableCell className="text-right">
                          <div className="flex justify-end gap-2">
                            <Button size="sm" variant="outline" aria-label={`Edit ${c.name}`} onClick={() => openEdit(c)}>Edit</Button>
                            <Button size="sm" variant="destructive" aria-label={`Delete ${c.name}`}
                              onClick={() => windows.open(`delete ${c.id}`, (close) => <DeleteCredentialDialog credential={c} close={close} />)}>
                              Delete credential
                            </Button>
                          </div>
                        </TableCell>
                      )}
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
          <Note>Stages name a credential by its name. Secrets are stored encrypted and never shown again.</Note>
        </>
      )}


    </div>
  );
}

// CredentialDialog adds a driver credential or edits one (a window, D229).
function CredentialDialog({ editing, close }: { editing: DriverCredential | null; close: () => void }) {
  const id = useId();
  const create = useCreateDriverCredential();
  const update = useUpdateDriverCredential();
  const [kind, setKind] = useState<DriverCredentialKind>(editing?.kind ?? "argocd");
  const [form, setForm] = useState<DriverCredentialForm>(editing ? formOf(editing) : blankForm());
  const [formError, setFormError] = useState("");

  const patch = (p: Partial<DriverCredentialForm>) => setForm((f) => ({ ...f, ...p }));

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = requestOf(form, { create: !editing, kind });
    if (!r.ok) {
      setFormError(r.error);
      return;
    }
    setFormError("");
    if (editing) {
      update.mutate({ id: editing.id, ...r.request }, { onSuccess: (c) => { close(); toast(`Updated credential ${c.name}.`); } });
    } else {
      create.mutate(r.request, { onSuccess: (c) => { close(); toast(`Added credential ${c.name}.`); } });
    }
  };

  return (
    <Dialog open onOpenChange={(o) => { if (!o && !create.isPending && !update.isPending) close(); }}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{editing ? `Edit ${editing.name}` : "Add driver credential"}</DialogTitle>
          <DialogDescription>
            {editing
              ? "Change the endpoint or user. Leave the secret empty to keep the stored one."
              : kindHelp(kind)}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-3">
          <WriteError error={create.error || update.error} />
          {formError && <p role="alert" className="text-xs text-bad">{formError}</p>}

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <label className="field-label" htmlFor={`${id}-kind`}>Kind</label>
              <Select id={`${id}-kind`} value={kind} disabled={!!editing}
                onChange={(e) => setKind(e.target.value as DriverCredentialKind)}>
                {driverCredentialKinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
              </Select>
            </div>
            <div className="space-y-1">
              <label className="field-label" htmlFor={`${id}-name`}>Name</label>
              <Input id={`${id}-name`} required value={form.name} disabled={!!editing} onChange={(e) => patch({ name: e.target.value })}
                placeholder={kind === "argocd" ? "stage-argocd" : "ghcr"} />
              <p className="text-xs text-muted-fg">Stages name the credential by this.</p>
            </div>
          </div>

          <div className="space-y-1">
            <label className="field-label" htmlFor={`${id}-endpoint`}>{kind === "argocd" ? "Server URL" : "Registry host"}</label>
            <Input id={`${id}-endpoint`} required value={form.endpoint} onChange={(e) => patch({ endpoint: e.target.value })}
              placeholder={endpointPlaceholder(kind)} />
          </div>

          {kind === "oci-registry" && (
            <div className="space-y-1">
              <label className="field-label" htmlFor={`${id}-user`}>Username</label>
              <Input id={`${id}-user`} required autoComplete="off" value={form.username} onChange={(e) => patch({ username: e.target.value })} />
            </div>
          )}

          <div className="space-y-1">
            <label className="field-label" htmlFor={`${id}-secret`}>{kind === "argocd" ? "API token" : "Token or password"}</label>
            <Input id={`${id}-secret`} type="password" autoComplete="new-password" value={form.secret}
              onChange={(e) => patch({ secret: e.target.value })}
              placeholder={editing ? `Secret ${editing.secret_hint} set, leave empty to keep` : "Paste the secret"} />
            <p className="text-xs text-muted-fg">
              {editing ? "Type a new secret to rotate it. The stored one is never shown." : "Stored encrypted. It cannot be read back."}
            </p>
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={create.isPending || update.isPending}>
              {editing ? "Save changes" : "Add credential"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// DeleteCredentialDialog confirms removing a driver credential (a window).
function DeleteCredentialDialog({ credential, close }: { credential: DriverCredential; close: () => void }) {
  const remove = useDeleteDriverCredential();
  const confirmDelete = () => {
    const c = credential;
    remove.mutate(c.id, { onSuccess: () => { close(); toast(`Deleted credential ${c.name}.`); } });
  };

  return (
    <AlertDialog open onOpenChange={(o) => { if (!o && !remove.isPending) close(); }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {credential.name}?</AlertDialogTitle>
          <AlertDialogDescription>
            Its secret is removed. A stage that names it fails, for good, until it names another credential.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <WriteError error={remove.error} />
        <AlertDialogFooter>
          <AlertDialogCancel disabled={remove.isPending}>Keep it</AlertDialogCancel>
          <Button variant="destructive" disabled={remove.isPending} onClick={confirmDelete}>
            Delete credential
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
