import { expect, test } from "bun:test";
import {
  addVariantOf, blankForm, contextLabel, dropModel, effortLabel, effortOptions, filterModels, formOf, formatPrice, kindLabel, pickModel,
  pickedModels, priceLabel, priceOfVariant, removeVariant, requestOf, setVariant, storedByUpstream, syncLabel, unpricedModels,
  unpricedVariants, variantLabel, windowOptions, type DiscoveredModel, type ModelProvider,
} from "./providers";

const stored: ModelProvider = {
  id: "p1", kind: "anthropic", name: "Anthropic", api: "anthropic", has_key: true, created_at: "", updated_at: "",
  models: [
    { id: "claude-sonnet-4-5-high", label: "Claude Sonnet 4.5 - High", upstream_id: "claude-sonnet-4-5", display_name: "Claude Sonnet 4.5", reasoning_effort: "high",
      context_window: null, input_usd_per_mtok: 3, output_usd_per_mtok: 15, price_source: "litellm", rpm: 50, tpm: null },
    { id: "claude-old", label: "claude-old", upstream_id: "claude-old", context_window: null, input_usd_per_mtok: null, output_usd_per_mtok: null, rpm: null, tpm: null },
  ],
};

const sonnet: DiscoveredModel = {
  id: "claude-sonnet-4-5", display_name: "Claude Sonnet 4.5", context_windows: [200000, 1000000], default_context_window: 200000,
  reasoning_efforts: ["low", "medium", "high"], input_usd_per_mtok: 3, output_usd_per_mtok: 15, price_source: "litellm",
};
const haiku: DiscoveredModel = {
  id: "claude-haiku-4-5", display_name: "Claude Haiku 4.5", context_windows: [200000], default_context_window: 200000,
  reasoning_efforts: [], input_usd_per_mtok: null, output_usd_per_mtok: null, price_source: "",
};

test("labels and prices read for people", () => {
  expect(kindLabel("openrouter")).toBe("OpenRouter");
  expect(formatPrice(3)).toBe("$3");
  expect(formatPrice(0.075)).toBe("$0.075");
  expect(formatPrice(null)).toBe("no price");
  expect(priceLabel(stored.models[0]!)).toBe("in $3 / out $15 per MTok (gateway price table)");
  expect(priceLabel(stored.models[1]!)).toContain("budgets do not apply");
  expect(unpricedModels(stored)).toEqual(["claude-old"]);
});

test("a variant reads like a picker entry: model, effort, window", () => {
  expect(effortLabel("")).toBe("Default");
  expect(effortLabel("xhigh")).toBe("Extra high");
  expect(contextLabel(200000)).toBe("200K");
  expect(contextLabel(1000000)).toBe("1M");
  expect(variantLabel("Claude Opus 5.5", "claude-opus-5-5", "medium", null)).toBe("Claude Opus 5.5 - Medium");
  expect(variantLabel("Claude Opus 5.5", "claude-opus-5-5", "high", 1000000)).toBe("Claude Opus 5.5 - High, 1M");
  expect(variantLabel("", "gpt-5", "", null)).toBe("gpt-5");
});

test("a save that could not reach the gateway says so", () => {
  expect(syncLabel({ gateway_synced: true })).toEqual({ label: "Gateway serves it", tone: "ok" });
  expect(syncLabel({ gateway_synced: false, gateway_error: "dial tcp" }).tone).toBe("warn");
});

test("editing never prefills the key, keeps limits, and sends no price", () => {
  const f = formOf(stored);
  expect(f.apiKey).toBe("");
  expect(f.variants[0]).toMatchObject({ upstream: "claude-sonnet-4-5", effort: "high", window: null, rpm: 50, displayName: "Claude Sonnet 4.5" });
  const r = requestOf(f, { create: false });
  expect(r.ok && r.request.api_key).toBeUndefined();
  expect(r.ok && r.request.kind).toBeUndefined();
  expect(r.ok && r.request.models[0]).toEqual({
    upstream_id: "claude-sonnet-4-5", display_name: "Claude Sonnet 4.5", reasoning_effort: "high", context_window: null, rpm: 50, tpm: null,
  });
  expect(JSON.stringify(r.ok && r.request)).not.toContain("usd_per_mtok");
});

test("rotating the key sends it, trimmed", () => {
  const r = requestOf({ ...formOf(stored), apiKey: "  sk-new  " }, { create: false });
  expect(r.ok && r.request.api_key).toBe("sk-new");
});

test("create needs a name, a key and a model", () => {
  expect(requestOf(blankForm(), { create: true, kind: "openai" })).toEqual({ ok: false, error: "Name is required." });
  const f = { ...blankForm(), name: "OpenAI" };
  expect(requestOf(f, { create: true, kind: "openai" })).toEqual({ ok: false, error: "The API key is required." });
  expect(requestOf({ ...f, apiKey: "sk-1" }, { create: true, kind: "openai" })).toEqual({ ok: false, error: "Pick at least one model." });
  const r = requestOf(pickModel({ ...f, apiKey: "sk-1" }, sonnet), { create: true, kind: "anthropic" });
  expect(r.ok && r.request).toMatchObject({ kind: "anthropic", name: "OpenAI", api_key: "sk-1", models: [{ upstream_id: "claude-sonnet-4-5", reasoning_effort: "", context_window: null }] });
});

test("picking a model adds its default variant once; dropping it removes every variant", () => {
  let f = pickModel(blankForm(), sonnet);
  f = pickModel(f, sonnet);
  expect(f.variants).toHaveLength(1);
  f = pickModel(f, haiku);
  expect([...pickedModels(f)]).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5"]);
  f = addVariantOf(f, "claude-sonnet-4-5", sonnet);
  f = addVariantOf(f, "claude-sonnet-4-5", sonnet);
  expect(f.variants.filter((v) => v.upstream === "claude-sonnet-4-5").map((v) => v.effort)).toEqual(["", "low", "medium"]);
  // The new variants sit next to their model, ahead of the next one.
  expect(f.variants.map((v) => v.upstream)).toEqual(["claude-sonnet-4-5", "claude-sonnet-4-5", "claude-sonnet-4-5", "claude-haiku-4-5"]);
  expect(dropModel(f, "claude-sonnet-4-5").variants.map((v) => v.upstream)).toEqual(["claude-haiku-4-5"]);
  const key = f.variants[1]!.key;
  expect(removeVariant(f, key).variants).toHaveLength(3);
  expect(setVariant(f, key, { effort: "high", window: 1000000 }).variants[1]).toMatchObject({ effort: "high", window: 1000000 });
});

test("the same model, effort and window twice is refused", () => {
  let f = { ...pickModel(blankForm(), sonnet), name: "A", apiKey: "k" };
  f = { ...f, variants: [...f.variants, { ...f.variants[0]!, key: 99 }] };
  const r = requestOf(f, { create: true, kind: "anthropic" });
  expect(!r.ok && r.error).toContain("picked twice");
});

test("a model without a price cannot be saved, and the page says which", () => {
  const f = pickModel(pickModel(blankForm(), sonnet), haiku);
  const discovered = new Map([sonnet, haiku].map((m) => [m.id, m]));
  expect(unpricedVariants(f, discovered, new Map())).toEqual(["claude-haiku-4-5"]);
  // A model of the provider already stored with a price stays saveable while the list is not loaded.
  const edit = formOf(stored);
  const got = unpricedVariants(edit, new Map(), storedByUpstream(stored));
  expect(got).toEqual(["claude-old"]);
  expect(priceOfVariant(edit.variants[0]!, undefined, storedByUpstream(stored).get("claude-sonnet-4-5"))).toEqual({ input: 3, output: 15, source: "litellm", stored: true });
  expect(priceOfVariant(edit.variants[0]!, sonnet, undefined)).toEqual({ input: 3, output: 15, source: "litellm", stored: false });
});

test("a model offers only the efforts and windows it supports", () => {
  expect(effortOptions(sonnet, "")).toEqual(["", "low", "medium", "high"]);
  expect(effortOptions(haiku, "")).toEqual([""]);
  expect(effortOptions(undefined, "high")).toEqual(["", "high"]);
  expect(windowOptions(sonnet, null)).toEqual([null, 1000000]);
  expect(windowOptions(haiku, null)).toEqual([]);
  expect(windowOptions(undefined, 1000000)).toEqual([null, 1000000]);
});

test("search matches a model's name or id", () => {
  const all = [sonnet, haiku];
  expect(filterModels(all, "").map((m) => m.id)).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5"]);
  expect(filterModels(all, " HAIKU ").map((m) => m.id)).toEqual(["claude-haiku-4-5"]);
  expect(filterModels(all, "4.5").map((m) => m.id)).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5"]);
  expect(filterModels(all, "gpt")).toEqual([]);
});
