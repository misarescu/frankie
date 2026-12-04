import { useQuery } from "@tanstack/react-query";
import { KeyRoundIcon, PencilIcon, PlugIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { useCreateDriverCredential, useDeleteDriverCredential, useUpdateDriverCredential } from "@/api/mutations";
import { driverCredentialsQuery, meQuery } from "@/api/queries";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { useWindows } from "@/components/app/windows";
import { Alert } from "@/components/ui/alert";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import {
  blankForm, driverCredentialKinds, endpointPlaceholder, formOf, kindHelp, kindLabel, requestOf,
  type DriverCredential, type DriverCredentialForm, type DriverCredentialKind,
} from "@/driver-credentials";
import { ago } from "@/format";

const selectClass =
  "flex h-9 w-full border border-edge bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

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
    <div className="space-y-6">
      <PageHeader
        title="Driver credentials"
        sub="What release drivers log in with to reach Argo CD and container registries. Secrets are stored encrypted and never shown again; a stage's config names a credential."
        actions={admin ? <Button onClick={openNew}><PlusIcon className="size-3.5" />Add credential</Button> : undefined}
      />

      {!admin && <Alert tone="default"><p className="text-xs">Only an administrator can add, change or remove driver credentials.</p></Alert>}

      {credentials.isPending ? (
        <LoadingState rows={3} />
      ) : credentials.isError ? (
        <ErrorState what="driver credentials" error={credentials.error} onRetry={() => void credentials.refetch()} />
      ) : list.length === 0 ? (
        <EmptyState icon={<PlugIcon className="size-6" />} title="No driver credentials yet"
          action={admin ? <Button onClick={openNew}><PlusIcon className="size-3.5" />Add credential</Button> : undefined}>
          Add an Argo CD token or a registry login so a stage can use the argocd or registry driver.
        </EmptyState>
      ) : (
        <div className="space-y-4">
          {list.map((c) => (
            <Card key={c.id} aria-label={c.name}>
              <CardHeader>
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <CardTitle className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]">
                      <PlugIcon className="size-4 shrink-0 text-muted-fg" />{c.name}
                      <Badge tone="neutral">{kindLabel(c.kind)}</Badge>
                    </CardTitle>
                    <CardDescription className="mono [overflow-wrap:anywhere]">{c.endpoint}</CardDescription>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="ok"><KeyRoundIcon className="size-3" /><span className="mono">{c.secret_hint}</span></Badge>
                    {admin && (
                      <>
                        <Button size="sm" variant="ghost" aria-label={`Edit ${c.name}`} onClick={() => openEdit(c)}>
                          <PencilIcon className="size-3.5" />
                        </Button>
                        <Button size="sm" variant="ghost" aria-label={`Delete ${c.name}`}
                          onClick={() => windows.open(`delete ${c.id}`, (close) => <DeleteCredentialDialog credential={c} close={close} />)}>
                          <Trash2Icon className="size-3.5" />
                        </Button>
                      </>
                    )}
                  </div>
                </div>
              </CardHeader>
              <CardContent className="space-y-1 text-xs text-muted-fg">
                {c.username && <p>User <span className="mono [overflow-wrap:anywhere]">{c.username}</span></p>}
                <p>
                  {c.updated_by ? `Last changed by ${c.updated_by}, ` : "Changed "}
                  {ago(c.updated_at)}
                </p>
              </CardContent>
            </Card>
          ))}
        </div>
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
              <label className="text-xs font-medium" htmlFor={`${id}-kind`}>Kind</label>
              <select id={`${id}-kind`} className={selectClass} value={kind} disabled={!!editing}
                onChange={(e) => setKind(e.target.value as DriverCredentialKind)}>
                {driverCredentialKinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
              </select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-name`}>Name</label>
              <Input id={`${id}-name`} required value={form.name} disabled={!!editing} onChange={(e) => patch({ name: e.target.value })}
                placeholder={kind === "argocd" ? "stage-argocd" : "ghcr"} />
              <p className="text-xs text-muted-fg">Stages name the credential by this.</p>
            </div>
          </div>

          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-endpoint`}>{kind === "argocd" ? "Server URL" : "Registry host"}</label>
            <Input id={`${id}-endpoint`} required value={form.endpoint} onChange={(e) => patch({ endpoint: e.target.value })}
              placeholder={endpointPlaceholder(kind)} />
          </div>

          {kind === "oci-registry" && (
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-user`}>Username</label>
              <Input id={`${id}-user`} required autoComplete="off" value={form.username} onChange={(e) => patch({ username: e.target.value })} />
            </div>
          )}

          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-secret`}>{kind === "argocd" ? "API token" : "Token or password"}</label>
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
            <Trash2Icon className="size-3.5" />Delete credential
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
