// Model providers managed in Settings > Model providers (M14, D166, D170). The
// API key is write-only: the API says whether one is stored, never what it is.
// A person picks models from the provider's own list, an effort and a context
// window for each; prices come from a catalog and are never typed.

export type ProviderKind = "anthropic" | "openai" | "openrouter" | "gemini";

export const providerKinds: ProviderKind[] = ["anthropic", "openai", "openrouter", "gemini"];

/** A model variant a provider serves: an upstream model with an effort and a window. */
export type ProviderModel = {
  /** The variant's id, which the gateway serves it under. */
  id: string;
  /** `<kind>/<id>`, the ref a role or workflow names. */
  ref?: string;
  /** How a picker names it, e.g. "Claude Sonnet 5.5 - High, 1M". */
  label: string;
  /** The id the provider knows the model by. */
  upstream_id: string;
  display_name?: string;
  /** "" is the model's default. */
  reasoning_effort?: string;
  /** null is the model's default window. */
  context_window: number | null;
  input_usd_per_mtok: number | null;
  output_usd_per_mtok: number | null;
  /** The catalog the price came from; absent on a price set before catalogs. */
  price_source?: string;
  price_fetched_at?: string;
  rpm: number | null;
  tpm: number | null;
};

export type ModelProvider = {
  id: string;
  kind: ProviderKind;
  name: string;
  api: string;
  api_base?: string;
  has_key: boolean;
  models: ProviderModel[];
  created_by?: string;
  updated_by?: string;
  created_at: string;
  updated_at: string;
};

/** What a save answers: the provider and whether the gateway serves it now. */
export type ProviderWrite = ModelProvider & { gateway_synced: boolean; gateway_error?: string };

/** What a delete answers. */
export type ProviderDelete = { deleted: string; gateway_synced: boolean; gateway_error?: string };

/** A model the provider offers (POST /api/providers/discover), with what it supports. */
export type DiscoveredModel = {
  id: string;
  display_name: string;
  /** The windows a variant may ask for; the default one first. Empty when unknown. */
  context_windows: number[];
  default_context_window: number;
  /** The levels the model takes; empty for a model that does not reason. */
  reasoning_efforts: string[];
  input_usd_per_mtok: number | null;
  output_usd_per_mtok: number | null;
  price_source: string;
};

export type DiscoverRequest = { kind?: ProviderKind; api_base?: string; api_key?: string; provider_id?: string };
export type DiscoverResponse = { models: DiscoveredModel[] };
export type LookupResponse = { found: boolean; model?: DiscoveredModel };

/** A model variant as the API takes it. The id and the prices are the server's. */
export type ModelRequest = {
  upstream_id: string;
  display_name: string;
  reasoning_effort: string;
  context_window: number | null;
  rpm: number | null;
  tpm: number | null;
};

export type ProviderRequest = {
  kind?: ProviderKind;
  name: string;
  api_base: string;
  /** Left out when the stored key stays. */
  api_key?: string;
  models: ModelRequest[];
};

export function kindLabel(k: ProviderKind): string {
  switch (k) {
    case "anthropic": return "Anthropic";
    case "openai": return "OpenAI";
    case "openrouter": return "OpenRouter";
    case "gemini": return "Gemini";
  }
}

/** A reasoning level as a person reads it. "" is the model's default. */
export function effortLabel(level: string): string {
  if (level === "") return "Default";
  if (level === "xhigh") return "Extra high";
  if (level === "none") return "No reasoning";
  return level.charAt(0).toUpperCase() + level.slice(1);
}

/** A context window as a person reads it: "200K", "1M". */
export function contextLabel(tokens: number): string {
  if (tokens >= 1_000_000) return Number.isInteger(tokens / 1_000_000) ? `${tokens / 1_000_000}M` : `${(tokens / 1_000_000).toFixed(1)}M`;
  if (tokens >= 1000) return `${Math.floor(tokens / 1000)}K`;
  return String(tokens);
}

/** The name a picker shows for a variant: "Claude Opus 5.5 - High, 1M". */
export function variantLabel(displayName: string, upstream: string, effort: string, window: number | null): string {
  const parts: string[] = [];
  if (effort !== "") parts.push(effortLabel(effort));
  if (window !== null) parts.push(contextLabel(window));
  const name = displayName || upstream;
  return parts.length ? `${name} - ${parts.join(", ")}` : name;
}

/** A price per million tokens, "$3" or "$0.075", or "no price" when none is set. */
export function formatPrice(p: number | null | undefined): string {
  if (p === null || p === undefined) return "no price";
  return `$${Number(p.toFixed(4))}`;
}

/** "in $3 / out $15 per MTok", with the catalog it came from when known. */
export function priceLabel(m: Pick<ProviderModel, "input_usd_per_mtok" | "output_usd_per_mtok" | "price_source">): string {
  if (m.input_usd_per_mtok === null || m.output_usd_per_mtok === null) return "no price: budgets do not apply";
  const base = `in ${formatPrice(m.input_usd_per_mtok)} / out ${formatPrice(m.output_usd_per_mtok)} per MTok`;
  return m.price_source ? `${base} (${sourceLabel(m.price_source)})` : base;
}

/** The catalog a price came from, for a person. */
export function sourceLabel(source: string): string {
  switch (source) {
    case "litellm": return "gateway price table";
    case "openrouter": return "OpenRouter";
    default: return source;
  }
}

/** What the gateway sync of a save says. */
export function syncLabel(w: { gateway_synced: boolean; gateway_error?: string }): { label: string; tone: "ok" | "warn" } {
  if (w.gateway_synced) return { label: "Gateway serves it", tone: "ok" };
  return { label: w.gateway_error ? "Saved, gateway not updated" : "Saved", tone: "warn" };
}

/** One variant the form will save. */
export type VariantRow = {
  /** Stable while the form is open. */
  key: number;
  upstream: string;
  displayName: string;
  /** "" is the model's default. */
  effort: string;
  /** null is the model's default window. */
  window: number | null;
  rpm: number | null;
  tpm: number | null;
};

export type ProviderForm = { name: string; apiBase: string; apiKey: string; variants: VariantRow[] };

let nextKey = 1;

export function blankForm(): ProviderForm {
  return { name: "", apiBase: "", apiKey: "", variants: [] };
}

/** The form of a stored provider; the key is never prefilled. */
export function formOf(p: ModelProvider): ProviderForm {
  return {
    name: p.name,
    apiBase: p.api_base ?? "",
    apiKey: "",
    variants: p.models.map((m) => ({
      key: nextKey++,
      upstream: m.upstream_id || m.id,
      displayName: m.display_name ?? "",
      effort: m.reasoning_effort ?? "",
      window: m.context_window,
      rpm: m.rpm,
      tpm: m.tpm,
    })),
  };
}

/** The upstream ids the form has picked. */
export function pickedModels(form: ProviderForm): Set<string> {
  return new Set(form.variants.map((v) => v.upstream));
}

/** A new variant of a model at its defaults. */
export function newVariant(m: Pick<DiscoveredModel, "id" | "display_name">): VariantRow {
  return { key: nextKey++, upstream: m.id, displayName: m.display_name, effort: "", window: null, rpm: null, tpm: null };
}

/** Picks a model: adds its default variant unless it is already picked. */
export function pickModel(form: ProviderForm, m: Pick<DiscoveredModel, "id" | "display_name">): ProviderForm {
  if (pickedModels(form).has(m.id)) return form;
  return { ...form, variants: [...form.variants, newVariant(m)] };
}

/** Drops every variant of a model. */
export function dropModel(form: ProviderForm, upstream: string): ProviderForm {
  return { ...form, variants: form.variants.filter((v) => v.upstream !== upstream) };
}

/** Another variant of a picked model, with the first effort not taken yet. */
export function addVariantOf(form: ProviderForm, upstream: string, info: DiscoveredModel | undefined): ProviderForm {
  const own = form.variants.filter((v) => v.upstream === upstream);
  if (own.length === 0) return form;
  const taken = new Set(own.map((v) => `${v.effort}|${v.window ?? ""}`));
  const efforts = ["", ...(info?.reasoning_efforts ?? [])];
  const effort = efforts.find((e) => !taken.has(`${e}|${own[own.length - 1]!.window ?? ""}`)) ?? "";
  const at = form.variants.lastIndexOf(own[own.length - 1]!);
  const copy: VariantRow = { ...own[own.length - 1]!, key: nextKey++, effort };
  return { ...form, variants: [...form.variants.slice(0, at + 1), copy, ...form.variants.slice(at + 1)] };
}

export function setVariant(form: ProviderForm, key: number, patch: Partial<VariantRow>): ProviderForm {
  return { ...form, variants: form.variants.map((v) => (v.key === key ? { ...v, ...patch } : v)) };
}

export function removeVariant(form: ProviderForm, key: number): ProviderForm {
  return { ...form, variants: form.variants.filter((v) => v.key !== key) };
}

/** The models whose name or id contains the query, case-insensitively. */
export function filterModels(models: DiscoveredModel[], query: string): DiscoveredModel[] {
  const q = query.trim().toLowerCase();
  if (!q) return models;
  return models.filter((m) => m.id.toLowerCase().includes(q) || m.display_name.toLowerCase().includes(q));
}

/** What the page knows about a variant's price: the catalog's answer for its model, else what is stored. */
export type PriceInfo = { input: number; output: number; source: string; stored: boolean };

export function priceOfVariant(v: VariantRow, discovered: DiscoveredModel | undefined, stored: ProviderModel | undefined): PriceInfo | null {
  if (discovered && discovered.input_usd_per_mtok !== null && discovered.output_usd_per_mtok !== null) {
    return { input: discovered.input_usd_per_mtok, output: discovered.output_usd_per_mtok, source: discovered.price_source, stored: false };
  }
  if (stored && stored.input_usd_per_mtok !== null && stored.output_usd_per_mtok !== null) {
    return { input: stored.input_usd_per_mtok, output: stored.output_usd_per_mtok, source: stored.price_source ?? "", stored: true };
  }
  return null;
}

/** The picked models no price is known for: they cannot be saved. */
export function unpricedVariants(form: ProviderForm, discovered: Map<string, DiscoveredModel>, stored: Map<string, ProviderModel>): string[] {
  const out: string[] = [];
  for (const v of form.variants) {
    if (priceOfVariant(v, discovered.get(v.upstream), stored.get(v.upstream)) === null && !out.includes(v.upstream)) out.push(v.upstream);
  }
  return out;
}

/** The stored variants of a provider by upstream id, for prices of models not in the loaded list. */
export function storedByUpstream(p: Pick<ModelProvider, "models"> | null): Map<string, ProviderModel> {
  const out = new Map<string, ProviderModel>();
  for (const m of p?.models ?? []) if (!out.has(m.upstream_id || m.id)) out.set(m.upstream_id || m.id, m);
  return out;
}

export type RequestResult = { ok: true; request: ProviderRequest } | { ok: false; error: string };

/**
 * requestOf turns the form into the API's request, or says what is wrong in
 * the person's words. On create the key is required; on update an empty key
 * stays out of the request so the stored one is kept.
 */
export function requestOf(form: ProviderForm, mode: { create: true; kind: ProviderKind } | { create: false }): RequestResult {
  const name = form.name.trim();
  if (!name) return { ok: false, error: "Name is required." };
  const key = form.apiKey.trim();
  if (mode.create && !key) return { ok: false, error: "The API key is required." };
  if (form.variants.length === 0) return { ok: false, error: "Pick at least one model." };
  const models: ModelRequest[] = [];
  const seen = new Set<string>();
  for (const v of form.variants) {
    const id = v.upstream.trim();
    if (!id) return { ok: false, error: "Every model needs an id." };
    const same = `${id}|${v.effort}|${v.window ?? ""}`;
    if (seen.has(same)) return { ok: false, error: `${variantLabel(v.displayName, id, v.effort, v.window)} is picked twice.` };
    seen.add(same);
    models.push({ upstream_id: id, display_name: v.displayName, reasoning_effort: v.effort, context_window: v.window, rpm: v.rpm, tpm: v.tpm });
  }
  const request: ProviderRequest = { name, api_base: form.apiBase.trim(), models };
  if (mode.create) request.kind = mode.kind;
  if (key) request.api_key = key;
  return { ok: true, request };
}

/** Models that run without a price, which budgets cannot cap (only from before catalogs). */
export function unpricedModels(p: Pick<ModelProvider, "models">): string[] {
  return p.models.filter((m) => m.input_usd_per_mtok === null || m.output_usd_per_mtok === null).map((m) => m.id);
}

/** The effort options a model offers: its default first. */
export function effortOptions(info: DiscoveredModel | undefined, current: string): string[] {
  const levels = info?.reasoning_efforts ?? [];
  return ["", ...levels, ...(current !== "" && !levels.includes(current) ? [current] : [])];
}

/** The context window options a model offers; null is the default. Empty when it offers no choice. */
export function windowOptions(info: DiscoveredModel | undefined, current: number | null): (number | null)[] {
  const windows = info?.context_windows ?? [];
  if (windows.length <= 1 && current === null) return [];
  const extra = current !== null && !windows.includes(current) ? [current] : [];
  return [null, ...windows.filter((w) => w !== info?.default_context_window), ...extra];
}
