import { expect, test } from "bun:test";
import { blankForm, formOf, formatPrice, kindLabel, priceLabel, requestOf, syncLabel, unpricedModels, type ModelProvider } from "./providers";

const stored: ModelProvider = {
  id: "p1", kind: "anthropic", name: "Anthropic", api: "anthropic", has_key: true, created_at: "", updated_at: "",
  models: [
    { id: "claude-sonnet-4-5", input_usd_per_mtok: 3, output_usd_per_mtok: 15, rpm: 50, tpm: null },
    { id: "claude-new", input_usd_per_mtok: null, output_usd_per_mtok: null, rpm: null, tpm: null },
  ],
};

test("labels and prices read for people", () => {
  expect(kindLabel("openrouter")).toBe("OpenRouter");
  expect(formatPrice(3)).toBe("$3");
  expect(formatPrice(0.075)).toBe("$0.075");
  expect(formatPrice(null)).toBe("no price");
  expect(priceLabel(stored.models[0]!)).toBe("in $3 / out $15 per MTok");
  expect(priceLabel(stored.models[1]!)).toContain("budgets do not apply");
  expect(unpricedModels(stored)).toEqual(["claude-new"]);
});

test("a save that could not reach the gateway says so", () => {
  expect(syncLabel({ gateway_synced: true })).toEqual({ label: "Gateway serves it", tone: "ok" });
  expect(syncLabel({ gateway_synced: false, gateway_error: "dial tcp" }).tone).toBe("warn");
});

test("editing never prefills the key and keeps rpm and tpm", () => {
  const f = formOf(stored);
  expect(f.apiKey).toBe("");
  expect(f.models[0]).toEqual({ id: "claude-sonnet-4-5", input: "3", output: "15", rpm: 50, tpm: null });
  const r = requestOf(f, { create: false });
  expect(r.ok && r.request.api_key).toBeUndefined();
  expect(r.ok && r.request.kind).toBeUndefined();
  expect(r.ok && r.request.models[0]).toEqual({ id: "claude-sonnet-4-5", input_usd_per_mtok: 3, output_usd_per_mtok: 15, rpm: 50, tpm: null });
});

test("rotating the key sends it, trimmed", () => {
  const r = requestOf({ ...formOf(stored), apiKey: "  sk-new  " }, { create: false });
  expect(r.ok && r.request.api_key).toBe("sk-new");
});

test("create needs a name and a key; blank model rows are dropped", () => {
  expect(requestOf(blankForm(), { create: true, kind: "openai" })).toEqual({ ok: false, error: "Name is required." });
  const f = { ...blankForm(), name: "OpenAI" };
  expect(requestOf(f, { create: true, kind: "openai" })).toEqual({ ok: false, error: "The API key is required." });
  const r = requestOf({ ...f, apiKey: "sk-1", models: [{ id: "gpt-5", input: "1.25", output: "10", rpm: null, tpm: null }, { id: "", input: "", output: "", rpm: null, tpm: null }] }, { create: true, kind: "openai" });
  expect(r.ok && r.request).toEqual({ kind: "openai", name: "OpenAI", api_base: "", api_key: "sk-1", models: [{ id: "gpt-5", input_usd_per_mtok: 1.25, output_usd_per_mtok: 10, rpm: null, tpm: null }] });
});

test("model prices are both or neither, never negative, ids unique", () => {
  const base = { ...blankForm(), name: "X", apiKey: "k" };
  const row = (id: string, input: string, output: string) => ({ id, input, output, rpm: null, tpm: null });
  const err = (models: ReturnType<typeof row>[]) => {
    const r = requestOf({ ...base, models }, { create: true, kind: "gemini" });
    return r.ok ? "" : r.error;
  };
  expect(err([row("m", "1", "")])).toContain("both prices or neither");
  expect(err([row("m", "-1", "2")])).toContain("zero or more");
  expect(err([row("m", "abc", "2")])).toContain("zero or more");
  expect(err([row("", "1", "2")])).toContain("needs an id");
  expect(err([row("m", "", ""), row("m", "", "")])).toContain("twice");
  expect(err([row("m", "", "")])).toBe("");
});
