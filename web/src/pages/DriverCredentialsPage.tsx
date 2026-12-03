import { useQuery } from "@tanstack/react-query";
import { KeyRoundIcon, PencilIcon, PlugIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useState, type FormEvent } from "react";
import { useCreateDriverCredential, useDeleteDriverCredential, useUpdateDriverCredential } from "@/api/mutations";
import { driverCredentialsQuery, meQuery } from "@/api/queries";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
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
  "flex h-9 w-full rounded-md border border-border bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

export function DriverCredentialsPage() {
  useCrumbs([{ label: "Settings" }, { label: "Driver credentials" }]);
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const credentials = useQuery(driverCredentialsQuery());
  const create = useCreateDriverCredential();
  const update = useUpdateDriverCredential();
  const remove = useDeleteDriverCredential();

  const [dialog, setDialog] = useState(false);
  const [editing, setEditing] = useState<DriverCredential | null>(null);
  const [kind, setKind] = useState<DriverCredentialKind>("argocd");
  const [form, setForm] = useState<DriverCredentialForm>(blankForm());
  const [formError, setFormError] = useState("");
  const [deleting, setDeleting] = useState<DriverCredential | null>(null);

  if (me.isPending) return <LoadingState rows={4} />;

  const patch = (p: Partial<DriverCredentialForm>) => setForm((f) => ({ ...f, ...p }));

  const openNew = () => {
    setEditing(null);
    setKind("argocd");
    setForm(blankForm());
    setFormError("");
    create.reset();
    update.reset();
    setDialog(true);
  };

  const openEdit = (c: DriverCredential) => {
    setEditing(c);
    setKind(c.kind);
    setForm(formOf(c));
    setFormError("");
    create.reset();
    update.reset();
    setDialog(true);
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = requestOf(form, { create: !editing, kind });
    if (!r.ok) {
      setFormError(r.error);
      return;
    }
    setFormError("");
    if (editing) {
      update.mutate({ id: editing.id, ...r.request }, { onSuccess: (c) => { setDialog(false); toast(`Updated credential ${c.name}.`); } });
    } else {
      create.mutate(r.request, { onSuccess: (c) => { setDialog(false); toast(`Added credential ${c.name}.`); } });
    }
  };

  const confirmDelete = () => {
    if (!deleting) return;
    const c = deleting;
    remove.mutate(c.id, { onSuccess: () => { setDeleting(null); toast(`Deleted credential ${c.name}.`); } });
  };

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
                          onClick={() => { remove.reset(); setDeleting(c); }}>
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

      <Dialog open={dialog} onOpenChange={(o) => { if (!create.isPending && !update.isPending) setDialog(o); }}>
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
                <label className="text-xs font-medium" htmlFor="cred-kind">Kind</label>
                <select id="cred-kind" className={selectClass} value={kind} disabled={!!editing}
                  onChange={(e) => setKind(e.target.value as DriverCredentialKind)}>
                  {driverCredentialKinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
                </select>
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="cred-name">Name</label>
                <Input id="cred-name" required value={form.name} disabled={!!editing} onChange={(e) => patch({ name: e.target.value })}
                  placeholder={kind === "argocd" ? "stage-argocd" : "ghcr"} />
                <p className="text-xs text-muted-fg">Stages name the credential by this.</p>
              </div>
            </div>

            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="cred-endpoint">{kind === "argocd" ? "Server URL" : "Registry host"}</label>
              <Input id="cred-endpoint" required value={form.endpoint} onChange={(e) => patch({ endpoint: e.target.value })}
                placeholder={endpointPlaceholder(kind)} />
            </div>

            {kind === "oci-registry" && (
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="cred-user">Username</label>
                <Input id="cred-user" required autoComplete="off" value={form.username} onChange={(e) => patch({ username: e.target.value })} />
              </div>
            )}

            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="cred-secret">{kind === "argocd" ? "API token" : "Token or password"}</label>
              <Input id="cred-secret" type="password" autoComplete="new-password" value={form.secret}
                onChange={(e) => patch({ secret: e.target.value })}
                placeholder={editing ? `Secret ${editing.secret_hint} set, leave empty to keep` : "Paste the secret"} />
              <p className="text-xs text-muted-fg">
                {editing ? "Type a new secret to rotate it. The stored one is never shown." : "Stored encrypted. It cannot be read back."}
              </p>
            </div>

            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setDialog(false)}>Cancel</Button>
              <Button type="submit" disabled={create.isPending || update.isPending}>
                {editing ? "Save changes" : "Add credential"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <AlertDialog open={!!deleting} onOpenChange={(o) => { if (!o && !remove.isPending) setDeleting(null); }}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete {deleting?.name}?</AlertDialogTitle>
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
    </div>
  );
}
