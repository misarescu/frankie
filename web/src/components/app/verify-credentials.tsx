import { useQuery } from "@tanstack/react-query";
import { KeyRoundIcon, PlusIcon, RefreshCwIcon, Trash2Icon } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { useCreateVerifyCredential, useDeleteVerifyCredential, useRotateVerifyCredential } from "@/api/mutations";
import { verifyCredentialsQuery, verifyQuery } from "@/api/queries";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { useWindows } from "@/components/app/windows";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import { ago } from "@/format";
import { blankForm, byTarget, requestOf, type VerifyCredential, type VerifyCredentialForm } from "@/verify-credentials";

const selectClass =
  "flex h-9 w-full border border-edge bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// VerifyCredentialsCard is where a project's people keep the secrets a Verify
// run's session logs in with (M20, D247, D252): per target, named by the
// environment variable the session reads, sealed on the way in and shown only
// as a hint of their end. A person with the project's settings adds, rotates
// and deletes them.
export function VerifyCredentialsCard({ project }: { project: string }) {
  const credentials = useQuery(verifyCredentialsQuery(project));
  const overview = useQuery(verifyQuery(project));
  const windows = useWindows();
  const targets = (overview.data?.targets ?? []).map((t) => t.name);
  const groups = (list: VerifyCredential[]) => byTarget(targets, list);
  const openAdd = () => windows.open("verify credential", (close) => <AddDialog project={project} targets={targets} close={close} />);

  return (
    <Card role="region" aria-label="Verify credentials">
      <CardHeader>
        <div>
          <CardTitle>Verify credentials</CardTitle>
          <CardDescription>
            What a Verify run's session signs in with, as environment variables the feature map names. Stored encrypted; a secret is never shown again.
          </CardDescription>
        </div>
        <Button size="sm" variant="outline" onClick={openAdd}><PlusIcon className="size-3.5" />Add credential</Button>
      </CardHeader>
      <CardContent className="space-y-4">
        {credentials.isPending ? <LoadingState rows={2} />
          : credentials.isError && !credentials.data ? <ErrorState what="the Verify credentials" error={credentials.error} onRetry={() => void credentials.refetch()} />
          : (
            groups(credentials.data).length === 0
              ? <p className="text-[13px] text-muted-fg">No credentials yet, and no Verify target to give them to.</p>
              : groups(credentials.data).map((g) => (
                <section key={g.target} aria-label={`Credentials of ${g.target}`} className="space-y-1.5">
                  <h4 className="flex flex-wrap items-center gap-2 text-[13px] font-medium">
                    <span className="mono">{g.target}</span>
                    {!g.known && <Badge tone="warn">no such target</Badge>}
                  </h4>
                  {g.credentials.length === 0 ? <p className="text-xs text-muted-fg">None. A run of this target gets no secrets.</p> : (
                    <ul className="divide-y divide-line border border-line">
                      {g.credentials.map((c) => <li key={c.id}><CredentialRow project={project} credential={c} /></li>)}
                    </ul>
                  )}
                </section>
              ))
          )}
      </CardContent>
    </Card>
  );
}

function CredentialRow({ project, credential: c }: { project: string; credential: VerifyCredential }) {
  const windows = useWindows();
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 px-3 py-2 text-[13px]">
      <span className="mono min-w-0 flex-1 font-medium [overflow-wrap:anywhere]">{c.name}</span>
      <Badge tone="ok"><KeyRoundIcon className="size-3" /><span className="mono">{c.secret_hint}</span></Badge>
      <span className="text-xs text-muted-fg">{c.updated_by ? `changed by ${c.updated_by}, ` : "changed "}{ago(c.updated_at)}</span>
      <span className="flex items-center gap-1">
        <Button size="sm" variant="ghost" aria-label={`Rotate ${c.name} of ${c.target}`}
          onClick={() => windows.open(`rotate ${c.id}`, (close) => <RotateDialog project={project} credential={c} close={close} />)}>
          <RefreshCwIcon className="size-3.5" />
        </Button>
        <Button size="sm" variant="ghost" aria-label={`Delete ${c.name} of ${c.target}`}
          onClick={() => windows.open(`delete ${c.id}`, (close) => <DeleteDialog project={project} credential={c} close={close} />)}>
          <Trash2Icon className="size-3.5" />
        </Button>
      </span>
    </div>
  );
}

// AddDialog adds a credential to a target (a window, D229).
function AddDialog({ project, targets, close }: { project: string; targets: string[]; close: () => void }) {
  const id = useId();
  const create = useCreateVerifyCredential();
  const [form, setForm] = useState<VerifyCredentialForm>(blankForm(targets.length === 1 ? targets[0] : ""));
  const [formError, setFormError] = useState("");
  const patch = (p: Partial<VerifyCredentialForm>) => setForm((f) => ({ ...f, ...p }));

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = requestOf(form, { create: true });
    if (!r.ok) { setFormError(r.error); return; }
    setFormError("");
    create.mutate({ project, ...r.request }, { onSuccess: (c) => { close(); toast(`Added ${c.name} to ${c.target}.`); } });
  };

  return (
    <Dialog open onOpenChange={(o) => { if (!o && !create.isPending) close(); }}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>Add Verify credential</DialogTitle>
          <DialogDescription>The session of a run of the target gets the secret in an environment variable of this name.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-3">
          <WriteError error={create.error} />
          {formError && <p role="alert" className="text-xs text-bad">{formError}</p>}
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-target`}>Target</label>
              {targets.length > 0 ? (
                <select id={`${id}-target`} className={selectClass} value={form.target} onChange={(e) => patch({ target: e.target.value })}>
                  <option value="">Choose a target</option>
                  {targets.map((t) => <option key={t} value={t}>{t}</option>)}
                </select>
              ) : (
                <Input id={`${id}-target`} value={form.target} onChange={(e) => patch({ target: e.target.value })} placeholder="staging" />
              )}
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-name`}>Variable name</label>
              <Input id={`${id}-name`} className="mono" autoComplete="off" value={form.name} onChange={(e) => patch({ name: e.target.value })} placeholder="ADMIN_PASSWORD" />
            </div>
          </div>
          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-secret`}>Secret</label>
            <Input id={`${id}-secret`} type="password" autoComplete="new-password" value={form.secret} onChange={(e) => patch({ secret: e.target.value })} placeholder="Paste the secret" />
            <p className="text-xs text-muted-fg">Stored encrypted. It cannot be read back.</p>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={create.isPending}>{create.isPending ? "Adding…" : "Add credential"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// RotateDialog replaces a credential's secret; its target and name stay.
function RotateDialog({ project, credential: c, close }: { project: string; credential: VerifyCredential; close: () => void }) {
  const id = useId();
  const rotate = useRotateVerifyCredential();
  const [secret, setSecret] = useState("");
  const [formError, setFormError] = useState("");

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = requestOf({ target: c.target, name: c.name, secret }, { create: false });
    if (!r.ok) { setFormError(r.error); return; }
    setFormError("");
    rotate.mutate({ project, id: c.id, secret: r.request.secret }, { onSuccess: () => { close(); toast(`Changed the secret of ${c.name}.`); } });
  };

  return (
    <Dialog open onOpenChange={(o) => { if (!o && !rotate.isPending) close(); }}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Rotate {c.name}</DialogTitle>
          <DialogDescription>Replaces the secret of <span className="mono">{c.name}</span> for {c.target}. The one stored now ends in <span className="mono">{c.secret_hint}</span>.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-3">
          <WriteError error={rotate.error} />
          {formError && <p role="alert" className="text-xs text-bad">{formError}</p>}
          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-secret`}>New secret</label>
            <Input id={`${id}-secret`} type="password" autoComplete="new-password" value={secret} onChange={(e) => setSecret(e.target.value)} placeholder="Paste the new secret" />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={rotate.isPending}>{rotate.isPending ? "Saving…" : "Replace secret"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// DeleteDialog confirms removing a credential.
function DeleteDialog({ project, credential: c, close }: { project: string; credential: VerifyCredential; close: () => void }) {
  const remove = useDeleteVerifyCredential();
  const confirm = () => remove.mutate({ project, id: c.id }, { onSuccess: () => { close(); toast(`Deleted ${c.name} of ${c.target}.`); } });
  return (
    <AlertDialog open onOpenChange={(o) => { if (!o && !remove.isPending) close(); }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {c.name} of {c.target}?</AlertDialogTitle>
          <AlertDialogDescription>
            Its secret is removed. A Verify run of {c.target} no longer gets <span className="mono">{c.name}</span>, so a journey that needs it cannot sign in.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <WriteError error={remove.error} />
        <AlertDialogFooter>
          <AlertDialogCancel disabled={remove.isPending}>Keep it</AlertDialogCancel>
          <Button variant="destructive" disabled={remove.isPending} onClick={confirm}><Trash2Icon className="size-3.5" />Delete credential</Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
