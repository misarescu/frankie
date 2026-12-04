import { useQuery } from "@tanstack/react-query";
import { CpuIcon, KeyRoundIcon, PencilIcon, PlusIcon, Trash2Icon, XIcon } from "lucide-react";
import { useEffect, useId, useState, type FormEvent } from "react";
import { useCreateProvider, useDeleteProvider, useDiscoverModels, useUpdateProvider } from "@/api/mutations";
import { meQuery, modelProvidersQuery } from "@/api/queries";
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
import { ModelPicker } from "@/components/app/ModelPicker";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import {
  blankForm, formOf, kindLabel, priceLabel, providerKinds, requestOf, storedByUpstream, syncLabel, unpricedModels, unpricedVariants,
  type DiscoveredModel, type ModelProvider, type ProviderForm, type ProviderKind, type ProviderWrite,
} from "@/providers";

const selectClass =
  "flex h-9 w-full border border-edge bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// The gateway's state after the last save or delete, kept until the next one.
type SyncNote = { what: string; synced: boolean; error?: string };

export function ProvidersPage() {
  useCrumbs([{ label: "Settings" }, { label: "Model providers" }]);
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const providers = useQuery(modelProvidersQuery());
  const windows = useWindows();

  const [note, setNote] = useState<SyncNote | null>(null);

  if (me.isPending) return <LoadingState rows={4} />;


  const openNew = () => windows.open("provider", (close) => <ProviderDialog editing={null} close={close} onNote={setNote} />);
  const openEdit = (p: ModelProvider) => windows.open(`provider ${p.id}`, (close) => <ProviderDialog editing={p} close={close} onNote={setNote} />);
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
                            onClick={() => windows.open(`delete ${p.id}`, (close) => <DeleteProviderDialog provider={p} close={close} onNote={setNote} />)}>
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
                          <span className="min-w-0">
                            <span className="block [overflow-wrap:anywhere]">{m.label || m.id}</span>
                            <span className="mono block text-xs text-muted-fg [overflow-wrap:anywhere]">{p.kind}/{m.id}</span>
                          </span>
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


    </div>
  );
}

// ProviderDialog adds a provider or edits one, with the models picked from the
// provider's own list (a window, D229).
function ProviderDialog({ editing, close, onNote }: { editing: ModelProvider | null; close: () => void; onNote: (n: SyncNote) => void }) {
  const id = useId();
  const create = useCreateProvider();
  const update = useUpdateProvider();
  const discovery = useDiscoverModels();
  const [kind, setKind] = useState<ProviderKind>(editing?.kind ?? "anthropic");
  const [form, setForm] = useState<ProviderForm>(editing ? formOf(editing) : blankForm());
  const [formError, setFormError] = useState("");
  // Editing lists the provider's models with the key it already holds.
  useEffect(() => {
    if (editing?.has_key) discovery.mutate({ provider_id: editing.id });
  }, []);

  const patch = (p: Partial<ProviderForm>) => setForm((f) => ({ ...f, ...p }));
  // The provider's own list, read with the key typed here or, editing, the stored one.
  const canLoad = !!form.apiKey.trim() || !!editing?.has_key;
  const load = () => {
    setFormError("");
    if (editing) discovery.mutate({ provider_id: editing.id, api_base: form.apiBase.trim() || undefined, api_key: form.apiKey.trim() || undefined });
    else discovery.mutate({ kind, api_base: form.apiBase.trim() || undefined, api_key: form.apiKey.trim() });
  };

  const saved = (p: ProviderWrite, verb: string) => {
    close();
    onNote({ what: `${verb} ${p.name}`, synced: p.gateway_synced, error: p.gateway_error });
    toast(`${verb} provider ${p.name}.`);
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = requestOf(form, editing ? { create: false } : { create: true, kind });
    if (!r.ok) {
      setFormError(r.error);
      return;
    }
    const listed = new Map<string, DiscoveredModel>((discovery.data?.models ?? []).map((m) => [m.id, m]));
    const unpriced = unpricedVariants(form, listed, storedByUpstream(editing));
    if (unpriced.length > 0) {
      setFormError(`No catalog has a price for ${unpriced.join(", ")}. A model without a price cannot be saved, because budgets could not cap it. Remove it.`);
      return;
    }
    setFormError("");
    if (editing) update.mutate({ id: editing.id, ...r.request }, { onSuccess: (p) => saved(p, "Updated") });
    else create.mutate(r.request, { onSuccess: (p) => saved(p, "Added") });
  };

  return (
    <Dialog open onOpenChange={(o) => { if (!o && !create.isPending && !update.isPending) close(); }}>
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
              <label className="text-xs font-medium" htmlFor={`${id}-kind`}>Kind</label>
              <select id={`${id}-kind`} className={selectClass} value={kind} disabled={!!editing}
                onChange={(e) => setKind(e.target.value as ProviderKind)}>
                {providerKinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
              </select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-name`}>Name</label>
              <Input id={`${id}-name`} required value={form.name} onChange={(e) => patch({ name: e.target.value })} placeholder="e.g. Anthropic" />
            </div>
          </div>

          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-base`}>API base (optional)</label>
            <Input id={`${id}-base`} value={form.apiBase} onChange={(e) => patch({ apiBase: e.target.value })} placeholder="The provider's default" />
          </div>

          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-key`}>API key</label>
            <Input id={`${id}-key`} type="password" autoComplete="new-password" value={form.apiKey}
              onChange={(e) => patch({ apiKey: e.target.value })}
              placeholder={editing ? (editing.has_key ? "Key set, leave empty to keep" : "No key set") : "Paste the API key"} />
            <p className="text-xs text-muted-fg">
              {editing ? "Type a new key to rotate it. The stored key is never shown." : "Stored encrypted. It cannot be read back."}
            </p>
          </div>

          <ModelPicker kind={kind} form={form} setForm={(f) => setForm(f)} discovered={discovery.data?.models ?? null}
            loading={discovery.isPending} loadError={discovery.error?.message ?? ""} canLoad={canLoad} onLoad={load}
            stored={storedByUpstream(editing)} />

          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={create.isPending || update.isPending}>
              {editing ? "Save changes" : "Add provider"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// DeleteProviderDialog confirms removing a provider and its key (a window).
function DeleteProviderDialog({ provider, close, onNote }: { provider: ModelProvider; close: () => void; onNote: (n: SyncNote) => void }) {
  const remove = useDeleteProvider();
  const confirmDelete = () => {
    const p = provider;
    remove.mutate(p.id, {
      onSuccess: (res) => {
        close();
        onNote({ what: `Deleted ${p.name}`, synced: res.gateway_synced, error: res.gateway_error });
        toast(`Deleted provider ${p.name}.`);
      },
    });
  };

  return (
    <AlertDialog open onOpenChange={(o) => { if (!o && !remove.isPending) close(); }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {provider.name}?</AlertDialogTitle>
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
  );
}
