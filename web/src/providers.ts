// Model providers managed in Settings > Model providers (M14, D166). The API
// key is write-only: the API says whether one is stored, never what it is.

export type ProviderKind = "anthropic" | "openai" | "openrouter" | "gemini";

export const providerKinds: ProviderKind[] = ["anthropic", "openai", "openrouter", "gemini"];

export type ProviderModel = {
  id: string;
  /** `<kind>/<id>`, the ref a role or workflow names. */
  ref?: string;
  input_usd_per_mtok: number | null;
  output_usd_per_mtok: number | null;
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

/** A model as the API takes it. */
export type ModelRequest = {
  id: string;
  input_usd_per_mtok: number | null;
  output_usd_per_mtok: number | null;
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

/** A price per million tokens, "$3" or "$0.075", or "no price" when none is set. */
export function formatPrice(p: number | null | undefined): string {
  if (p === null || p === undefined) return "no price";
  return `$${Number(p.toFixed(4))}`;
}

/** "in $3 / out $15 per MTok", or a note that budgets do not apply. */
export function priceLabel(m: Pick<ProviderModel, "input_usd_per_mtok" | "output_usd_per_mtok">): string {
  if (m.input_usd_per_mtok === null || m.output_usd_per_mtok === null) return "no price: budgets do not apply";
  return `in ${formatPrice(m.input_usd_per_mtok)} / out ${formatPrice(m.output_usd_per_mtok)} per MTok`;
}

/** What the gateway sync of a save says. */
export function syncLabel(w: { gateway_synced: boolean; gateway_error?: string }): { label: string; tone: "ok" | "warn" } {
  if (w.gateway_synced) return { label: "Gateway serves it", tone: "ok" };
  return { label: w.gateway_error ? "Saved, gateway not updated" : "Saved", tone: "warn" };
}

/** One model row of the form: text fields, as typed. */
export type ModelRow = { id: string; input: string; output: string; rpm: number | null; tpm: number | null };

export type ProviderForm = { name: string; apiBase: string; apiKey: string; models: ModelRow[] };

export const blankModelRow = (): ModelRow => ({ id: "", input: "", output: "", rpm: null, tpm: null });

export function blankForm(): ProviderForm {
  return { name: "", apiBase: "", apiKey: "", models: [blankModelRow()] };
}

/** The form of a stored provider; the key is never prefilled. */
export function formOf(p: ModelProvider): ProviderForm {
  return {
    name: p.name,
    apiBase: p.api_base ?? "",
    apiKey: "",
    models: p.models.map((m) => ({
      id: m.id,
      input: m.input_usd_per_mtok === null ? "" : String(m.input_usd_per_mtok),
      output: m.output_usd_per_mtok === null ? "" : String(m.output_usd_per_mtok),
      rpm: m.rpm,
      tpm: m.tpm,
    })),
  };
}

function parsePrice(raw: string): number | null | "bad" {
  const t = raw.trim();
  if (t === "") return null;
  const n = Number(t);
  return Number.isFinite(n) && n >= 0 ? n : "bad";
}

export type RequestResult = { ok: true; request: ProviderRequest } | { ok: false; error: string };

/**
 * requestOf turns the form into the API's request, or says what is wrong in
 * the person's words. Blank model rows are dropped. On create the key is
 * required; on update an empty key stays out of the request so the stored one
 * is kept.
 */
export function requestOf(form: ProviderForm, mode: { create: true; kind: ProviderKind } | { create: false }): RequestResult {
  const name = form.name.trim();
  if (!name) return { ok: false, error: "Name is required." };
  const key = form.apiKey.trim();
  if (mode.create && !key) return { ok: false, error: "The API key is required." };
  const models: ModelRequest[] = [];
  const seen = new Set<string>();
  for (const row of form.models) {
    const id = row.id.trim();
    if (!id && !row.input.trim() && !row.output.trim()) continue;
    if (!id) return { ok: false, error: "Every model with a price needs an id." };
    if (seen.has(id)) return { ok: false, error: `Model ${id} is listed twice.` };
    seen.add(id);
    const input = parsePrice(row.input);
    const output = parsePrice(row.output);
    if (input === "bad" || output === "bad") return { ok: false, error: `Model ${id}: a price is a number of USD, zero or more.` };
    if ((input === null) !== (output === null)) return { ok: false, error: `Model ${id}: give both prices or neither.` };
    models.push({ id, input_usd_per_mtok: input, output_usd_per_mtok: output, rpm: row.rpm, tpm: row.tpm });
  }
  const request: ProviderRequest = { name, api_base: form.apiBase.trim(), models };
  if (mode.create) request.kind = mode.kind;
  if (key) request.api_key = key;
  return { ok: true, request };
}

/** Models that run without a price, which budgets cannot cap. */
export function unpricedModels(p: Pick<ModelProvider, "models">): string[] {
  return p.models.filter((m) => m.input_usd_per_mtok === null || m.output_usd_per_mtok === null).map((m) => m.id);
}
