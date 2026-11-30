import { useQuery } from "@tanstack/react-query";
import { CpuIcon, KeyRoundIcon, PencilIcon, PlusIcon, Trash2Icon, XIcon } from "lucide-react";
import { useState, type FormEvent } from "react";
import { useCreateProvider, useDeleteProvider, useUpdateProvider } from "@/api/mutations";
import { meQuery, modelProvidersQuery } from "@/api/queries";
import { isAdmin } from "@/auth";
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
  blankForm, blankModelRow, formOf, kindLabel, priceLabel, providerKinds, requestOf, syncLabel, unpricedModels,
  type ModelProvider, type ProviderForm, type ProviderKind, type ProviderWrite,
} from "@/providers";

const selectClass =
  "flex h-9 w-full rounded-md border border-border bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// The gateway's state after the last save or delete, kept until the next one.
type SyncNote = { what: string; synced: boolean; error?: string };

export function ProvidersPage() {
  useCrumbs([{ label: "Settings" }, { label: "Model providers" }]);
  const me = useQuery(meQuery());
  const admin = isAdmin(me.data?.role);
  const providers = useQuery(modelProvidersQuery());
  const create = useCreateProvider();
  const update = useUpdateProvider();
  const remove = useDeleteProvider();

  const [dialog, setDialog] = useState(false);
  const [editing, setEditing] = useState<ModelProvider | null>(null);
  const [kind, setKind] = useState<ProviderKind>("anthropic");
  const [form, setForm] = useState<ProviderForm>(blankForm());
  const [formError, setFormError] = useState("");
  const [deleting, setDeleting] = useState<ModelProvider | null>(null);
  const [note, setNote] = useState<SyncNote | null>(null);

  if (me.isPending) return <LoadingState rows={4} />;

  const patch = (p: Partial<ProviderForm>) => setForm((f) => ({ ...f, ...p }));
  const patchRow = (i: number, p: Partial<ProviderForm["models"][number]>) =>
    setForm((f) => ({ ...f, models: f.models.map((m, j) => (j === i ? { ...m, ...p } : m)) }));

  const openNew = () => {
    setEditing(null);
    setKind("anthropic");
    setForm(blankForm());
    setFormError("");
    create.reset();
    update.reset();
    setDialog(true);
  };

  const openEdit = (p: ModelProvider) => {
    setEditing(p);
    setKind(p.kind);
    setForm(formOf(p));
    setFormError("");
    create.reset();
    update.reset();
    setDialog(true);
  };

  const saved = (p: ProviderWrite, verb: string) => {
    setDialog(false);
    setNote({ what: `${verb} ${p.name}`, synced: p.gateway_synced, error: p.gateway_error });
    toast(`${verb} provider ${p.name}.`);
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = requestOf(form, editing ? { create: false } : { create: true, kind });
    if (!r.ok) {
      setFormError(r.error);
      return;
    }
    setFormError("");
    if (editing) update.mutate({ id: editing.id, ...r.request }, { onSuccess: (p) => saved(p, "Updated") });
    else create.mutate(r.request, { onSuccess: (p) => saved(p, "Added") });
  };

  const confirmDelete = () => {
    if (!deleting) return;
    const p = deleting;
    remove.mutate(p.id, {
      onSuccess: (res) => {
        setDeleting(null);
        setNote({ what: `Deleted ${p.name}`, synced: res.gateway_synced, error: res.gateway_error });
        toast(`Deleted provider ${p.name}.`);
      },
    });
  };

  const list = providers.data ?? [];
  const sync = note ? syncLabel({ gateway_synced: note.synced, gateway_error: note.error }) : null;

  return (
    <div className="space-y-6">
      <PageHeader
        title="Model providers"
        sub="The providers and models Frankie's agents can use. API keys are stored encrypted and never shown again."
        actions={admin ? (
          <Button onClick={openNew}><PlusIcon className="size-3.5" />Add provider</Button>
        ) : undefined}
      />

      {!admin && <Alert tone="default"><p className="text-xs">Only an administrator can add, change or remove providers.</p></Alert>}

      {note && sync && (
        <Alert tone={sync.tone === "ok" ? "default" : "warn"} role="status" className="items-start">
          <div className="min-w-0 flex-1 space-y-0.5 [overflow-wrap:anywhere]">
            <p className="font-medium">{note.what}: {sync.label.toLowerCase()}.</p>
            {note.error && <p className="text-xs">{note.error}. The change is saved; the gateway catches up on its next sync.</p>}
          </div>
          <Button variant="ghost" size="sm" aria-label="Dismiss" onClick={() => setNote(null)}><XIcon className="size-3.5" /></Button>
        </Alert>
      )}

      {providers.isPending ? (
        <LoadingState rows={3} />
      ) : providers.isError ? (
        <ErrorState what="model providers" error={providers.error} onRetry={() => void providers.refetch()} />
      ) : list.length === 0 ? (
        <EmptyState icon={<CpuIcon className="size-6" />} title="No model providers yet"
          action={admin ? <Button onClick={openNew}><PlusIcon className="size-3.5" />Add provider</Button> : undefined}>
          Add a provider with its API key so agents have models to run on.
        </EmptyState>
      ) : (
        <div className="space-y-4">
          {list.map((p) => {
            const unpriced = unpricedModels(p);
            return (
              <Card key={p.id} aria-label={p.name}>
                <CardHeader>
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0">
                      <CardTitle className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]">
                        <CpuIcon className="size-4 shrink-0 text-muted-fg" />{p.name}
                        <Badge tone="neutral">{kindLabel(p.kind)}</Badge>
                      </CardTitle>
                      <CardDescription className="mono [overflow-wrap:anywhere]">{p.api_base || "default API base"}</CardDescription>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge tone={p.has_key ? "ok" : "warn"}>
                        <KeyRoundIcon className="size-3" />{p.has_key ? "Key set" : "No key"}
                      </Badge>
                      {admin && (
                        <>
                          <Button size="sm" variant="ghost" aria-label={`Edit ${p.name}`} onClick={() => openEdit(p)}>
                            <PencilIcon className="size-3.5" />
                          </Button>
                          <Button size="sm" variant="ghost" aria-label={`Delete ${p.name}`}
                            onClick={() => { remove.reset(); setDeleting(p); }}>
                            <Trash2Icon className="size-3.5" />
                          </Button>
                        </>
                      )}
                    </div>
                  </div>
                </CardHeader>
                <CardContent className="space-y-2">
                  {p.models.length === 0 ? (
                    <p className="text-sm text-muted-fg">No models listed.</p>
                  ) : (
                    <ul className="divide-y divide-line rounded-md border border-line">
                      {p.models.map((m) => (
                        <li key={m.id} className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-0.5 px-3 py-2 text-sm">
                          <span className="mono [overflow-wrap:anywhere]">{p.kind}/{m.id}</span>
                          <span className="text-xs text-muted-fg">{priceLabel(m)}</span>
                        </li>
                      ))}
                    </ul>
                  )}
                  {unpriced.length > 0 && (
                    <p className="text-xs text-muted-fg">Without a price, budgets do not apply to {unpriced.join(", ")}.</p>
                  )}
                  <p className="text-xs text-muted-fg">
                    {p.updated_by ? `Last changed by ${p.updated_by}` : "Seeded"}
                  </p>
                </CardContent>
              </Card>
            );
          })}
        </div>
      )}

      <Dialog open={dialog} onOpenChange={(o) => { if (!create.isPending && !update.isPending) setDialog(o); }}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>{editing ? `Edit ${editing.name}` : "Add provider"}</DialogTitle>
            <DialogDescription>
              {editing
                ? "Change the name, API base or models. Leave the key empty to keep the stored one."
                : "Agents reach the provider through the gateway, which holds the key; agents never see it."}
            </DialogDescription>
          </DialogHeader>
          <form onSubmit={submit} className="space-y-3">
            <WriteError error={create.error || update.error} />
            {formError && <p role="alert" className="text-xs text-bad">{formError}</p>}

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="prov-kind">Kind</label>
                <select id="prov-kind" className={selectClass} value={kind} disabled={!!editing}
                  onChange={(e) => setKind(e.target.value as ProviderKind)}>
                  {providerKinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
                </select>
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="prov-name">Name</label>
                <Input id="prov-name" required value={form.name} onChange={(e) => patch({ name: e.target.value })} placeholder="e.g. Anthropic" />
              </div>
            </div>

            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="prov-base">API base (optional)</label>
              <Input id="prov-base" value={form.apiBase} onChange={(e) => patch({ apiBase: e.target.value })} placeholder="The provider's default" />
            </div>

            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="prov-key">API key</label>
              <Input id="prov-key" type="password" autoComplete="new-password" value={form.apiKey}
                onChange={(e) => patch({ apiKey: e.target.value })}
                placeholder={editing ? (editing.has_key ? "Key set, leave empty to keep" : "No key set") : "Paste the API key"} />
              <p className="text-xs text-muted-fg">
                {editing ? "Type a new key to rotate it. The stored key is never shown." : "Stored encrypted. It cannot be read back."}
              </p>
            </div>

            <fieldset className="space-y-2">
              <legend className="text-xs font-medium">Models</legend>
              <p className="text-xs text-muted-fg">
                Prices are USD per million tokens. A model without a price still runs, but budgets do not apply to it.
              </p>
              {form.models.map((m, i) => (
                <div key={i} className="grid grid-cols-[1fr_auto] gap-2 sm:grid-cols-[1fr_6rem_6rem_auto]">
                  <Input aria-label={`Model ${i + 1} id`} className="col-span-2 sm:col-span-1" value={m.id}
                    onChange={(e) => patchRow(i, { id: e.target.value })} placeholder="model id, e.g. claude-sonnet-4-5" />
                  <Input aria-label={`Model ${i + 1} input USD per MTok`} inputMode="decimal" value={m.input}
                    onChange={(e) => patchRow(i, { input: e.target.value })} placeholder="input $" />
                  <Input aria-label={`Model ${i + 1} output USD per MTok`} inputMode="decimal" value={m.output}
                    onChange={(e) => patchRow(i, { output: e.target.value })} placeholder="output $" />
                  <Button type="button" variant="ghost" size="sm" aria-label={`Remove model ${i + 1}`}
                    onClick={() => setForm((f) => ({ ...f, models: f.models.filter((_, j) => j !== i) }))}>
                    <XIcon className="size-3.5" />
                  </Button>
                </div>
              ))}
              <Button type="button" variant="outline" size="sm" onClick={() => setForm((f) => ({ ...f, models: [...f.models, blankModelRow()] }))}>
                <PlusIcon className="size-3.5" />Add model
              </Button>
            </fieldset>

            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setDialog(false)}>Cancel</Button>
              <Button type="submit" disabled={create.isPending || update.isPending}>
                {editing ? "Save changes" : "Add provider"}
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
              Its API key is removed and its models stop being served. Roles that name them stop working until they use another model.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <WriteError error={remove.error} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={remove.isPending}>Keep it</AlertDialogCancel>
            <Button variant="destructive" disabled={remove.isPending} onClick={confirmDelete}>
              <Trash2Icon className="size-3.5" />Delete provider
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
