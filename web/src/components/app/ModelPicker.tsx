import { LoaderCircleIcon, PlusIcon, RefreshCwIcon, SearchIcon, XIcon } from "lucide-react";
import { useMemo, useState } from "react";
import { useLookupModel } from "@/api/mutations";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import {
  addVariantOf, contextLabel, dropModel, effortLabel, effortOptions, filterModels, formatPrice, pickModel, pickedModels, priceOfVariant,
  removeVariant, setVariant, sourceLabel, variantLabel, windowOptions,
  type DiscoveredModel, type ProviderForm, type ProviderKind, type ProviderModel, type VariantRow,
} from "@/providers";

const selectClass =
  "flex h-8 w-full rounded-md border border-border bg-bg px-2 py-1 text-xs text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// The price of a model as the checklist shows it: "$3 / $15", or a warning.
function PriceChip({ m }: { m: DiscoveredModel }) {
  if (m.input_usd_per_mtok === null || m.output_usd_per_mtok === null) return <Badge tone="warn">no price</Badge>;
  return <span className="text-xs text-muted-fg">{formatPrice(m.input_usd_per_mtok)} / {formatPrice(m.output_usd_per_mtok)}</span>;
}

/**
 * Picks the models of a provider from the list its own API gives (D170), one
 * entry per model with the effort and the context window each supports, and
 * shows the price a catalog has for it. A price is never typed: a model no
 * catalog prices is shown as such, and cannot be saved.
 */
export function ModelPicker({ kind, form, setForm, discovered, loading, loadError, canLoad, onLoad, stored }: {
  kind: ProviderKind;
  form: ProviderForm;
  setForm: (f: (f: ProviderForm) => ProviderForm) => void;
  /** The provider's list; null before it was loaded. */
  discovered: DiscoveredModel[] | null;
  loading: boolean;
  loadError: string;
  canLoad: boolean;
  onLoad: () => void;
  /** The provider's stored variants by upstream id, for the prices of models not in the list. */
  stored: Map<string, ProviderModel>;
}) {
  const [query, setQuery] = useState("");
  const [custom, setCustom] = useState<DiscoveredModel[]>([]);
  const [customId, setCustomId] = useState("");
  const [lookupNote, setLookupNote] = useState("");
  const lookup = useLookupModel();

  // The list, with the custom ids this form looked up in front.
  const all = useMemo(() => {
    const ids = new Set((discovered ?? []).map((m) => m.id));
    return [...custom.filter((m) => !ids.has(m.id)), ...(discovered ?? [])];
  }, [discovered, custom]);
  const byId = useMemo(() => new Map(all.map((m) => [m.id, m])), [all]);
  const shown = filterModels(all, query);
  const picked = pickedModels(form);

  const look = () => {
    const id = customId.trim();
    if (!id) return;
    setLookupNote("");
    lookup.mutate({ kind, id }, {
      onSuccess: (r) => {
        if (!r.found || !r.model) {
          setLookupNote(`No catalog has a price for ${id}, and a model without a price cannot be saved: budgets could not cap it.`);
          return;
        }
        const m = r.model;
        setCustom((c) => [...c.filter((x) => x.id !== m.id), m]);
        setForm((f) => pickModel(f, m));
        setCustomId("");
        setLookupNote(`Added ${m.display_name || m.id} at ${formatPrice(m.input_usd_per_mtok)} in / ${formatPrice(m.output_usd_per_mtok)} out per MTok (${sourceLabel(m.price_source)}).`);
      },
    });
  };

  const toggle = (m: DiscoveredModel, on: boolean) => setForm((f) => (on ? pickModel(f, m) : dropModel(f, m.id)));

  return (
    <fieldset className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <legend className="text-xs font-medium">Models</legend>
        <Button type="button" variant="outline" size="sm" disabled={!canLoad || loading} onClick={onLoad}>
          {loading ? <LoaderCircleIcon className="size-3.5 animate-spin" /> : <RefreshCwIcon className="size-3.5" />}
          {discovered ? "Reload models" : "Load models"}
        </Button>
      </div>
      {loadError && <p role="alert" className="text-xs text-bad [overflow-wrap:anywhere]">{loadError}</p>}
      {!discovered && !loading && !loadError && (
        <p className="text-xs text-muted-fg">
          {canLoad ? "Load the models this provider offers, then pick the ones agents may use." : "Enter the API key to load the models this provider offers."}
        </p>
      )}

      {all.length > 0 && (
        <div className="space-y-2">
          <div className="relative">
            <SearchIcon className="pointer-events-none absolute left-2.5 top-2.5 size-3.5 text-muted-fg" />
            <Input aria-label="Search models" className="pl-8" value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search models" />
          </div>
          <ul aria-label="Models the provider offers" className="max-h-56 divide-y divide-line overflow-auto rounded-md border border-line">
            {shown.length === 0 && <li className="px-3 py-2 text-xs text-muted-fg">No model matches &ldquo;{query}&rdquo;.</li>}
            {shown.map((m) => {
              const on = picked.has(m.id);
              return (
                <li key={m.id} className="flex items-center gap-3 px-3 py-1.5 text-sm">
                  <Checkbox id={`pick-${m.id}`} checked={on} aria-label={`Use ${m.display_name || m.id}`} onCheckedChange={(v) => toggle(m, v === true)} />
                  <label htmlFor={`pick-${m.id}`} className="min-w-0 flex-1 cursor-pointer">
                    <span className="block truncate">{m.display_name || m.id}</span>
                    {m.display_name && m.display_name !== m.id && <span className="mono block truncate text-xs text-muted-fg">{m.id}</span>}
                  </label>
                  <PriceChip m={m} />
                </li>
              );
            })}
          </ul>
        </div>
      )}

      <div className="space-y-1">
        <label className="text-xs font-medium" htmlFor="custom-model">Another model id</label>
        <div className="flex gap-2">
          <Input id="custom-model" value={customId} onChange={(e) => setCustomId(e.target.value)} placeholder="An id the list above lacks"
            onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); look(); } }} />
          <Button type="button" variant="outline" disabled={!customId.trim() || lookup.isPending} onClick={look}>
            {lookup.isPending ? <LoaderCircleIcon className="size-3.5 animate-spin" /> : <PlusIcon className="size-3.5" />}Look up price
          </Button>
        </div>
        {lookup.isError && <p role="alert" className="text-xs text-bad">{lookup.error.message}</p>}
        {lookupNote && <p role="status" className="text-xs text-muted-fg [overflow-wrap:anywhere]">{lookupNote}</p>}
      </div>

      <div className="space-y-2">
        <p className="text-xs font-medium">Picked ({form.variants.length})</p>
        {form.variants.length === 0 && <p className="text-xs text-muted-fg">Nothing picked yet.</p>}
        {form.variants.map((v) => (
          <VariantEditor key={v.key} v={v} info={byId.get(v.upstream)} stored={stored.get(v.upstream)} listLoaded={discovered !== null}
            onChange={(p) => setForm((f) => setVariant(f, v.key, p))}
            onAnother={() => setForm((f) => addVariantOf(f, v.upstream, byId.get(v.upstream)))}
            onRemove={() => setForm((f) => removeVariant(f, v.key))} />
        ))}
      </div>
    </fieldset>
  );
}

// One picked variant: the model, an effort and a window it supports, and the
// price a catalog has, read-only.
function VariantEditor({ v, info, stored, listLoaded, onChange, onAnother, onRemove }: {
  v: VariantRow;
  info: DiscoveredModel | undefined;
  stored: ProviderModel | undefined;
  listLoaded: boolean;
  onChange: (p: Partial<VariantRow>) => void;
  onAnother: () => void;
  onRemove: () => void;
}) {
  const label = variantLabel(v.displayName, v.upstream, v.effort, v.window);
  const efforts = effortOptions(info, v.effort);
  const windows = windowOptions(info, v.window);
  const price = priceOfVariant(v, info, stored);
  const longPrompt = v.window !== null && v.window > 200_000;
  return (
    <div className="rounded-md border border-line px-3 py-2" role="group" aria-label={label}>
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <p className="truncate text-sm font-medium">{v.displayName || v.upstream}</p>
          {v.displayName && v.displayName !== v.upstream && <p className="mono truncate text-xs text-muted-fg">{v.upstream}</p>}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button type="button" variant="ghost" size="sm" aria-label={`Add another variant of ${label}`} title="Add another effort or window of this model" onClick={onAnother}>
            <PlusIcon className="size-3.5" />
          </Button>
          <Button type="button" variant="ghost" size="sm" aria-label={`Remove ${label}`} onClick={onRemove}><XIcon className="size-3.5" /></Button>
        </div>
      </div>
      <div className="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-2">
        <label className="space-y-0.5 text-xs">
          <span className="font-medium">Reasoning</span>
          <select aria-label={`Reasoning of ${label}`} className={selectClass} value={v.effort} disabled={efforts.length <= 1} onChange={(e) => onChange({ effort: e.target.value })}>
            {efforts.map((e) => <option key={e} value={e}>{effortLabel(e)}</option>)}
          </select>
        </label>
        <label className="space-y-0.5 text-xs">
          <span className="font-medium">Context window</span>
          <select aria-label={`Context window of ${label}`} className={selectClass} value={v.window === null ? "" : String(v.window)} disabled={windows.length <= 1}
            onChange={(e) => onChange({ window: e.target.value === "" ? null : Number(e.target.value) })}>
            {(windows.length === 0 ? [null] : windows).map((w) => (
              <option key={w ?? "default"} value={w === null ? "" : String(w)}>
                {w === null ? (info?.default_context_window ? `${contextLabel(info.default_context_window)} (default)` : "Model default") : contextLabel(w)}
              </option>
            ))}
          </select>
        </label>
      </div>
      {!listLoaded && !info && <p className="mt-1 text-xs text-muted-fg">Load the models to change the effort or the window.</p>}
      <p className="mt-2 text-xs">
        {price ? (
          <span className="text-muted-fg">
            in {formatPrice(price.input)} / out {formatPrice(price.output)} per MTok
            {price.source ? ` (${sourceLabel(price.source)})` : " (set before price catalogs; refreshed daily)"}
            {longPrompt ? ". The long-prompt rate applies past 200K tokens." : ""}
          </span>
        ) : (
          <span className="text-bad">No catalog has a price for this model, so it cannot be saved: budgets could not cap it.</span>
        )}
      </p>
    </div>
  );
}
